package dataexport

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"norviq-api/internal/store/dataexportdb"
	"norviq-api/internal/testutil"

	"github.com/google/uuid"
)

// Every value of ExportType has its own case in exportRows. A value added to
// the enum without one fails here.
func TestEveryExportTypeIsHandled(t *testing.T) {
	app := testutil.NewApp(t, nil)
	q := dataexportdb.New(app.Deps.DB)
	user := app.CreateUser("types@example.com")
	_, kinds, _ := exportType("").SwiftEnum()
	for _, kind := range kinds {
		if _, err := exportRows(context.Background(), q, kind, user, filters{}); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	rows, err := exportRows(context.Background(), q, "everything", user, filters{})
	if !errors.Is(err, errUnknownExportType) || rows != nil {
		t.Errorf("unknown kind: rows %v, err %v", rows, err)
	}
}

// A stored export of a kind nobody handles fails instead of writing a file.
func TestUnknownExportTypeFailsTheExport(t *testing.T) {
	app := testutil.NewApp(t, nil)
	ctx := context.Background()
	q := dataexportdb.New(app.Deps.DB)
	user := app.CreateUser("unknown-type@example.com")
	id := uuid.New()
	if err := q.InsertExport(ctx, dataexportdb.InsertExportParams{
		ID: id, UserID: user, Type: "everything", Format: "csv", Status: "pending",
		CreatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	h := &handler{q: q, logger: slog.New(slog.DiscardHandler), dir: t.TempDir()}
	h.generate(ctx, id, user, "everything", "csv", filters{})
	found, err := q.ExportForUser(ctx, dataexportdb.ExportForUserParams{ID: id, UserID: user})
	if err != nil || len(found) != 1 {
		t.Fatalf("export: %d rows, %v", len(found), err)
	}
	if found[0].Status != "failed" || found[0].FilePath != nil {
		t.Fatalf("status %q, path %v", found[0].Status, found[0].FilePath)
	}
}
