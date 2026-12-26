//go:build windows

package pageant

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/masahide/OmniSSHAgent/internal/app"
	"github.com/masahide/OmniSSHAgent/internal/interfaces"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/windows"
)

var testClassID atomic.Uint64

type privatePageant struct {
	*Component
	class    string
	leftQuit chan bool
	post     func(uint32, uintptr) bool
}

func newPrivatePageant(b agent.ExtendedAgent, logger *slog.Logger) *privatePageant {
	return &privatePageant{
		Component: New(b, logger),
		class:     fmt.Sprintf("OmniSSHAgentTestPageant-%d-%d", os.Getpid(), testClassID.Add(1)),
		leftQuit:  make(chan bool, 1),
		post:      postPageantStop,
	}
}

func (p *privatePageant) Start(ctx context.Context) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := p.start(ctx, p.class, p.post)
	var msg message
	const wmQuit, pmRemove = 0x0012, 1
	peek := user32.NewProc("PeekMessageW")
	quit, _, _ := peek.Call(uintptr(unsafe.Pointer(&msg)), 0, wmQuit, wmQuit, pmRemove)
	wake, _, _ := peek.Call(uintptr(unsafe.Pointer(&msg)), 0, wmStopPageant, wmStopPageant, pmRemove)
	p.leftQuit <- quit != 0 || wake != 0
	return err
}

func (p *privatePageant) window(t *testing.T) uintptr {
	t.Helper()
	class, err := windows.UTF16PtrFromString(p.class)
	if err != nil {
		t.Fatal(err)
	}
	w, _, _ := procFindWindow.Call(uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(class)))
	var pid uint32
	procGetWindowThreadProcID.Call(w, uintptr(unsafe.Pointer(&pid)))
	if w == 0 || pid != uint32(os.Getpid()) {
		t.Fatal("private test window is unavailable")
	}
	return w
}

type pageantStates chan app.State

func (s pageantStates) SetState(state app.State) { s <- state }

type healthyListener struct{ stopped chan struct{} }

func (h healthyListener) Name() string { return "healthy" }
func (h healthyListener) Start(ctx context.Context) error {
	defer close(h.stopped)
	<-ctx.Done()
	return nil
}

func TestPageantWindowLifetime(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		unexpected, failFirst, quitFirst bool
	}{
		{name: "normal shutdown"},
		{name: "window lost", unexpected: true},
		{name: "retry on shutdown", failFirst: true},
		{name: "retry on window loss", unexpected: true, failFirst: true},
		{name: "quit ahead of successful retry", failFirst: true, quitFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			p := newPrivatePageant(agent.NewKeyring().(agent.ExtendedAgent), logger)
			var attempts atomic.Int32
			p.post = func(threadID uint32, window uintptr) bool {
				if attempts.Add(1) == 1 && tc.failFirst {
					return false
				}
				if tc.quitFirst {
					// Force an independent loop exit before the private wake.
					const wmQuit = 0x0012
					if ok, _, _ := procPostThreadMessage.Call(uintptr(threadID), wmQuit, 0, 0); ok == 0 {
						t.Error("could not queue test WM_QUIT")
					}
				}
				return postPageantStop(threadID, window)
			}
			healthy := healthyListener{make(chan struct{})}
			states := make(pageantStates, 8)
			a := app.New([]interfaces.Component{p, healthy}, states, logger)
			a.Run(t.Context())
			shutdown := func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := a.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(shutdown)
			if <-states != app.StateRunning {
				t.Fatal("expected both listeners running")
			}
			w := p.window(t)
			if tc.unexpected {
				// The owner thread processes WM_CLOSE and destroys its own window.
				const wmClose = 0x0010
				user32.NewProc("SendMessageW").Call(w, wmClose, 0, 0)
				if valid, _, _ := user32.NewProc("IsWindow").Call(w); valid != 0 {
					t.Fatal("test window survived WM_CLOSE")
				}
				select {
				case state := <-states:
					if state != app.StateDegraded || a.State() != app.StateDegraded {
						t.Fatalf("state after window loss = %s", state)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("window lost but state is %s", a.State())
				}
				select {
				case <-healthy.stopped:
					t.Fatal("healthy listener stopped")
				default:
				}
			}
			shutdown()
			select {
			case left := <-p.leftQuit:
				if left {
					t.Fatal("left a stop message on the Pageant thread")
				}
			default:
				t.Fatal("window thread did not finish cleanup")
			}
			if valid, _, _ := user32.NewProc("IsWindow").Call(w); valid != 0 {
				t.Fatal("window still exists after shutdown")
			}
			want := 0
			if tc.unexpected {
				want = 1
			}
			wantPosts := int32(1)
			if tc.failFirst {
				wantPosts++
			}
			if got := attempts.Load(); got != wantPosts {
				t.Fatalf("stop delivery attempts = %d, want %d", got, wantPosts)
			}
			if len(states) != 0 || strings.Count(logs.String(), "component=pageant") != want {
				t.Fatalf("unexpected transitions or diagnostics: %s", logs.String())
			}
		})
	}
}

type panicOnceAgent struct {
	agent.ExtendedAgent
	seen bool
}

func (b *panicOnceAgent) List() ([]*agent.Key, error) {
	if !b.seen {
		b.seen = true
		panic("inert-test-panic-marker")
	}
	return b.ExtendedAgent.List()
}

func TestPageantRequestPanicIsPrivateAndRecoverable(t *testing.T) {
	var logs bytes.Buffer
	p := newPrivatePageant(&panicOnceAgent{ExtendedAgent: agent.NewKeyring().(agent.ExtendedAgent)}, slog.New(slog.NewTextHandler(&logs, nil)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- p.Start(ctx) }()
	select {
	case err := <-p.Ready():
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not start")
	}
	w := p.window(t)
	for i, want := range []uintptr{0, 1} {
		result, response := sendListRequest(t, w)
		if result != want || i == 1 && response != 12 {
			t.Fatalf("request %d returned %d, want %d", i, result, want)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listener did not stop")
	}
	if !strings.Contains(logs.String(), "Pageant request panic") || strings.Contains(logs.String(), "inert-test-panic-marker") {
		t.Fatal("expected a fixed Pageant diagnostic without the recovered value")
	}
}

func sendListRequest(t *testing.T, w uintptr) (uintptr, byte) {
	t.Helper()
	name := fmt.Sprintf("PageantRequest%08x-list-%d", os.Getpid(), testClassID.Add(1))
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE, 0, 8196, namePtr)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(mapping)
	address, err := windows.MapViewOfFile(mapping, windows.FILE_MAP_WRITE, 0, 0, 8196)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.UnmapViewOfFile(address)
	memory := memoryAt(address, 8196)
	nameBytes := append([]byte(name), 0)
	data := copyDataStruct{Data: copyDataID, Size: uint32(len(nameBytes)), Pointer: uintptr(unsafe.Pointer(&nameBytes[0]))}
	copy(memory, []byte{0, 0, 0, 1, 11})
	result, _, _ := user32.NewProc("SendMessageW").Call(w, wmCopyData, 0, uintptr(unsafe.Pointer(&data)))
	runtime.KeepAlive(nameBytes)
	return result, memory[4]
}
