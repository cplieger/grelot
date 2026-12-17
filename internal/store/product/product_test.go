package product

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

func TestOpenNeverCreates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grelot.db")
	f, err := Open(t.Context(), path, Options{Build: "test"})
	skipUnsupported(t, err)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open of a missing file answered %v, %v; want fs.ErrNotExist", f, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open left a data file: %v", err)
	}
}

func TestFileID(t *testing.T) {
	tf := newFile(t, nil)
	first := tf.id
	if first == "" {
		t.Fatal("Create wrote no FileID")
	}
	t.Run("a reopen keeps it", func(t *testing.T) {
		tf.close(t)
		f, err := Open(t.Context(), tf.path, tf.options())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		tf.File = f
		if f.id != first {
			t.Errorf("FileID %q after a reopen, want %q", f.id, first)
		}
	})
	t.Run("another file has another", func(t *testing.T) {
		other := newFile(t, nil)
		if other.id == first {
			t.Errorf("two files share FileID %q", first)
		}
	})
	t.Run("Create refuses an existing path", func(t *testing.T) {
		tf.close(t)
		if _, err := Create(t.Context(), tf.path, tf.options()); !errors.Is(err, fs.ErrExist) {
			t.Errorf("Create over a file answered %v, want fs.ErrExist", err)
		}
	})
}

func TestCommitUnknownEndsTheProcess(t *testing.T) {
	var armed atomic.Bool
	tf := newFile(t, func(o bolttable.Options) bolttable.Options {
		return bolttabletest.WithFaults(o, bolttabletest.Faults{AfterMeta: func(bolttabletest.Commit) bool { return armed.Load() }})
	})
	if !tf.Healthy() {
		t.Fatal("a new file reads unhealthy")
	}
	armed.Store(true)
	err := tf.update(t.Context(), probe)
	armed.Store(false)
	if !errors.Is(err, bolttable.ErrCommitUnknown) {
		t.Fatalf("update answered %v, want ErrCommitUnknown", err)
	}
	if n := tf.fatal.calls(); n != 1 {
		t.Errorf("Fatal called %d times, want 1", n)
	}
	if !strings.Contains(tf.log.String(), `"msg":"store.commit.unknown"`) {
		t.Errorf("no store.commit.unknown line in %s", tf.log.String())
	}
	if tf.Healthy() {
		t.Error("a fenced file reads healthy")
	}
	t.Run("a later write answers unavailable", func(t *testing.T) {
		if err := tf.update(t.Context(), probe); !errors.Is(err, store.ErrUnavailable) {
			t.Errorf("update on a fenced file answered %v, want store.ErrUnavailable", err)
		}
		if n := tf.fatal.calls(); n != 1 {
			t.Errorf("Fatal called %d times, want 1", n)
		}
	})
}

func TestClosedFileAnswersUnavailable(t *testing.T) {
	tf := newFile(t, nil)
	tf.close(t)
	if err := tf.update(t.Context(), probe); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("update answered %v, want store.ErrUnavailable", err)
	}
	err := tf.view(t.Context(), func(*bolttable.ReadTx) error { return nil })
	if !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("view answered %v, want store.ErrUnavailable", err)
	}
}

func TestRefusalCommitsNothing(t *testing.T) {
	tf := newFile(t, nil)
	refused := errors.New("refused")
	err := tf.update(t.Context(), func(tx *bolttable.Tx) error {
		if err := probe(tx); err != nil {
			return err
		}
		return refused
	})
	if !errors.Is(err, refused) || errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("update answered %v, want the refusal as is", err)
	}
	err = tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		if _, found, err := meta.Get(r, "probe"); err != nil || found {
			t.Errorf("the refused write's row: found %v, %v", found, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("view: %v", err)
	}
}

func probe(tx *bolttable.Tx) error {
	return meta.Put(tx, "probe", &fileMeta{ID: "probe"})
}

func TestIDsStopAtTheJSONLimit(t *testing.T) {
	s := bolttable.Must(bolttable.NewSchema("grelot-test"))
	ns := bolttable.Must(s.Namespace("t", bolttable.NamespaceOptions{ID: "t"}))
	rows := bolttable.Must(bolttable.DefineTable(ns, 0x01, "rows", bolttable.Uint64Key{},
		bolttable.JSON[struct{}](bolttable.JSONOptions{}), bolttable.TableOptions{ID: "t.rows"}))
	db, err := bolttable.Create(t.Context(), filepath.Join(t.TempDir(), "t.db"), s, bolttable.Options{Name: "t", Build: "test"}, nil)
	skipUnsupported(t, err)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), closeWait)
		defer cancel()
		_ = db.Close(ctx)
	})
	t.Run("the last JSON-safe id", func(t *testing.T) {
		err := db.Update(t.Context(), func(tx *bolttable.Tx) error {
			if err := rows.RaiseSequence(tx, ids.Max-1); err != nil {
				return err
			}
			id, err := nextID(tx, rows, "row")
			if id != ids.Max {
				t.Errorf("nextID = %d, %v; want %d", id, err, int64(ids.Max))
			}
			return err
		})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	})
	t.Run("past it", func(t *testing.T) {
		err := db.Update(t.Context(), func(tx *bolttable.Tx) error {
			_, err := nextID(tx, rows, "row")
			return err
		})
		if err == nil || err.Error() != "product: row ids are spent" {
			t.Errorf("nextID past the limit answered %v, want the spent refusal", err)
		}
	})
}

// TestEveryTableIsDeclaredInSchemaGo lists every table the schema holds
// against the IDs schema.go declares, so a table declared anywhere else
// fails here.
func TestEveryTableIsDeclaredInSchemaGo(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "schema.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	ast.Inspect(file, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if sel, isSel := cl.Type.(*ast.SelectorExpr); !isSel || sel.Sel.Name != "TableOptions" {
			return true
		}
		for _, e := range cl.Elts {
			kv, isKV := e.(*ast.KeyValueExpr)
			if !isKV {
				continue
			}
			if key, isKey := kv.Key.(*ast.Ident); !isKey || key.Name != "ID" {
				continue
			}
			lit, isLit := kv.Value.(*ast.BasicLit)
			if !isLit {
				t.Fatalf("a table ID in schema.go is not a literal: %#v", kv.Value)
			}
			id, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			declared = append(declared, id)
		}
		return true
	})
	var held []string
	for _, ti := range schema.Tables() {
		held = append(held, ti.ID)
	}
	slices.Sort(declared)
	slices.Sort(held)
	if len(held) == 0 || !slices.Equal(held, declared) {
		t.Errorf("the schema holds tables %q, schema.go declares %q", held, declared)
	}
}

func TestMetaCodecGolden(t *testing.T) {
	bolttabletest.GoldenValues(t, metaCodec, "testdata/meta.golden", map[string]fileMeta{
		"file_id": {ID: "MFRGGZDFMZTWQ2LKNNWG23TPOA"},
	})
}
