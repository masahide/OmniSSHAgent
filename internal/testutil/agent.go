package testutil

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// CheckInvalidAgentAdd exercises a component's connection handler in memory.
// The regular agent client rejects invalid keys before sending a request.
func CheckInvalidAgentAdd(t *testing.T, serve func(net.Conn), handshake func(net.Conn)) {
	t.Helper()
	server, client := net.Pipe()
	defer client.Close()
	go serve(server)
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if handshake != nil {
		handshake(client)
	}

	// An empty Ed25519 identity must fail without reaching the keyring.
	request := ssh.Marshal(struct {
		Type    string `sshtype:"17"` // SSH_AGENTC_ADD_IDENTITY
		Public  []byte
		Private []byte
		Comment string
	}{Type: ssh.KeyAlgoED25519})
	if _, err := client.Write(binary.BigEndian.AppendUint32(nil, uint32(len(request)))); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write(request); err != nil {
		t.Fatal(err)
	}
	var reply [5]byte
	if _, err := io.ReadFull(client, reply[:]); err != nil {
		t.Fatal(err)
	}
	if reply != [5]byte{0, 0, 0, 1, 5} { // SSH_AGENT_FAILURE
		t.Fatal("expected a failure for the empty identity")
	}
	if keys, err := agent.NewClient(client).List(); err != nil || len(keys) != 0 {
		t.Fatal("expected a responsive agent with no keys after the rejected add")
	}
}
