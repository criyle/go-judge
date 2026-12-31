package env

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMountConfigYAML(t *testing.T) {
	m, err := readMountConfig("../mount.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if m.WorkDir != "/w" || m.UID != 1536 || m.GID != 1536 || !m.Proc || len(m.Mount) == 0 || !m.Mount[0].Readonly || len(m.SymLinks) == 0 || len(m.MaskPaths) == 0 {
		t.Fatalf("unexpected mount config: %+v", m)
	}
	path := filepath.Join(t.TempDir(), "mount.yaml")
	for _, input := range []string{"uid: 1.5", "gid: null", "gid: 4294967296", "mount: [{readOnly: true}]", "proc: true\nproc: false", "proc: true\n---\nproc: false"} {
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readMountConfig(path); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}
