package keeper

import (
	"context"
	"os"
	"testing"
	"time"
	_ "unsafe" // for linkname

	"github.com/rossetv/icloud-mcp/internal/atomicfile"
)

// A sync to disk at every write of the state is most of a test's time.
//
//go:linkname writeState github.com/rossetv/icloud-mcp/internal/keeper/state.writeFile
var writeState func(path string, data []byte) error

func TestMain(m *testing.M) {
	writeState = unsynced
	os.Exit(m.Run())
}

// unsynced is atomicfile.Write without the syncs: the file is replaced whole.
func unsynced(path string, data []byte) error {
	tmp := path + ".unsynced"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Not parallel: it runs while the other tests wait, so the switch is its own.
func TestAStartOverTheRealWriteKeepsWhatItDid(t *testing.T) {
	writeState = atomicfile.Write
	defer func() { writeState = unsynced }()
	w := makeWorld(t)
	w.signIn()
	w.pass(5 * time.Minute)
	w.restart()
	w.k.Check(context.Background())
	w.restart()
	if st, f := w.k.load(); f != "" || st.LastGood != w.now() {
		t.Error("the check was not kept", f)
	}
}
