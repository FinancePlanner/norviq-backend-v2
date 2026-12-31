package tsv

import (
	"archive/zip"
	"bytes"
	"slices"
	"strings"
	"testing"
)

// entry is a zip entry holding content.
func entry(t *testing.T, content string) *zip.File {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	e, err := w.Create("TABLE.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return z.File[0]
}

func read(t *testing.T, content string, columns, optional []string) ([]string, error) {
	t.Helper()
	var rows []string
	err := Read(entry(t, content), columns, optional, func(_ int, v [][]byte) error {
		rows = append(rows, string(bytes.Join(v, []byte("|"))))
		return nil
	})
	return rows, err
}

func TestReadOptionalColumns(t *testing.T) {
	// The values come in the order asked, and a missing optional one is empty
	// in its place.
	got, err := read(t, "A\tB\tC\n1\t2\t3\n4\t5\t6\n", []string{"C"}, []string{"NONE", "A"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"3||1", "6||4"}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

func TestReadWantsItsColumns(t *testing.T) {
	_, err := read(t, "A\n1\n", []string{"A", "B"}, nil)
	if err == nil || err.Error() != "TABLE.tsv: no column B" {
		t.Fatalf("error = %v", err)
	}
}

func TestReadNamesACutLine(t *testing.T) {
	got, err := read(t, "A\tB\n1\t2\n3", []string{"A"}, nil)
	if err == nil || !strings.Contains(err.Error(), "TABLE.tsv line 3: 1 columns, want 2") {
		t.Fatalf("error = %v", err)
	}
	if !slices.Equal(got, []string{"1"}) {
		t.Fatalf("rows = %q", got)
	}
}
