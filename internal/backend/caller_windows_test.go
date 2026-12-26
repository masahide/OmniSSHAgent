//go:build windows

package backend

import "testing"

func TestParentProcessesChecksEachGeneration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		parents map[uint32]uint32
		created map[uint32]int64
		want    int
	}{
		{"bounded", map[uint32]uint32{1: 2, 2: 3, 3: 4, 4: 5, 5: 6}, map[uint32]int64{2: 9, 3: 8, 4: 7, 5: 6, 6: 5}, 4},
		{"newer parent", map[uint32]uint32{1: 2}, map[uint32]int64{2: 11}, 0},
		{"newer grandparent", map[uint32]uint32{1: 2, 2: 3}, map[uint32]int64{2: 8, 3: 9}, 1},
		{"unknown creation time", map[uint32]uint32{1: 2}, nil, 0},
		{"cycle", map[uint32]uint32{1: 2, 2: 1}, map[uint32]int64{1: 10, 2: 10}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(pid uint32) (string, string, int64) {
				return "parent.exe", "", tc.created[pid]
			}
			got := parentProcesses(1, 10, 10, tc.parents, lookup)
			if len(got) != tc.want {
				t.Fatalf("parents=%v, want %d", got, tc.want)
			}
			for i, p := range got {
				if p.PID != uint32(i+2) || p.Name != "parent.exe" {
					t.Fatalf("unexpected parent at %d: %+v", i, p)
				}
			}
		})
	}
}
