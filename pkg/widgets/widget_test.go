//go:build !android

package widgets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/roffe/browse"
)

// showDialog rejects an operation it does not know without showing anything.
func TestShowDialogUnknownOp(t *testing.T) {
	paths, err := showDialog("print", browse.Options{Title: "t"})
	if err == nil || err.Error() != `unknown file dialog operation "print"` {
		t.Errorf("error %v, want the unknown operation", err)
	}
	if errors.Is(err, browse.ErrCancelled) {
		t.Error("unknown operation reported as a cancel")
	}
	if paths != nil {
		t.Errorf("paths %q, want none", paths)
	}
}

func TestInDirDialogsPassCleanedDir(t *testing.T) {
	app := test.NewTempApp(t)
	defer app.Quit()

	tmp := t.TempDir()
	sampleFile := filepath.Join(tmp, "pull.csv")
	if err := os.WriteFile(sampleFile, []byte("Time\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pass a dir with forward slashes to confirm cleanDialogDir normalizes it.
	dirtyDir := filepath.ToSlash(tmp) + "/"
	wantDir := filepath.Clean(tmp)

	old := FileDialog
	t.Cleanup(func() { FileDialog = old })

	type call struct {
		op string
		o  browse.Options
	}
	asked := make(chan call, 4)
	FileDialog = func(op string, o browse.Options) ([]string, error) {
		asked <- call{op: op, o: o}
		if op == opFolder {
			return []string{tmp}, nil
		}
		return []string{sampleFile}, nil
	}

	waitCall := func(name string) call {
		t.Helper()
		select {
		case c := <-asked:
			return c
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not invoke FileDialog", name)
			return call{}
		}
	}

	done := make(chan struct{}, 4)

	SelectFileInDir(dirtyDir, func(r fyne.URIReadCloser) {
		r.Close()
		done <- struct{}{}
	}, "Log file", "csv")
	if c := waitCall("SelectFileInDir"); c.op != opOpenFile || c.o.Dir != wantDir {
		t.Errorf("SelectFileInDir got (%q, dir=%q), want (%q, dir=%q)", c.op, c.o.Dir, opOpenFile, wantDir)
	}

	SelectFilesInDir(dirtyDir, func(rs []fyne.URIReadCloser) {
		for _, r := range rs {
			r.Close()
		}
		done <- struct{}{}
	}, "Log file", "csv")
	if c := waitCall("SelectFilesInDir"); c.op != opOpenFiles || c.o.Dir != wantDir {
		t.Errorf("SelectFilesInDir got (%q, dir=%q), want (%q, dir=%q)", c.op, c.o.Dir, opOpenFiles, wantDir)
	}

	SaveFileInDir(dirtyDir, func(string) {
		done <- struct{}{}
	}, "Patch", "json", "p.json")
	if c := waitCall("SaveFileInDir"); c.op != opSaveFile || c.o.Dir != wantDir {
		t.Errorf("SaveFileInDir got (%q, dir=%q), want (%q, dir=%q)", c.op, c.o.Dir, opSaveFile, wantDir)
	}

	SelectFolderInDir(dirtyDir, "Select folder", func(string) {
		done <- struct{}{}
	})
	if c := waitCall("SelectFolderInDir"); c.op != opFolder || c.o.Dir != wantDir {
		t.Errorf("SelectFolderInDir got (%q, dir=%q), want (%q, dir=%q)", c.op, c.o.Dir, opFolder, wantDir)
	}

	// Bare SelectFiles leaves Dir empty so existing tests/contracts stay intact.
	SelectFiles(func(rs []fyne.URIReadCloser) {
		for _, r := range rs {
			r.Close()
		}
		done <- struct{}{}
	}, "Log file", "csv")
	if c := waitCall("SelectFiles"); c.op != opOpenFiles || c.o.Dir != "" {
		t.Errorf("SelectFiles got (%q, dir=%q), want (%q, dir=\"\")", c.op, c.o.Dir, opOpenFiles)
	}
}
