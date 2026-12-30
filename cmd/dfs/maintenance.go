package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/davidsarkany/dfs/internal/size"
	"github.com/davidsarkany/dfs/internal/store"
)

// openExisting is openStore for commands that make no sense without records. Otherwise, all
// content in a data directory that still waits for its Snapshot would look left over.
func openExisting(ctx context.Context, getenv func(string) string, stderr io.Writer) (*store.Store, error) {
	st, err := store.OpenExisting(ctx, readSettings(getenv).dataDir, slog.New(slog.NewTextHandler(stderr, nil)))
	if errors.Is(err, store.ErrNoRecords) {
		err = fmt.Errorf("%w. A Snapshot can take its place: `dfs restore` lists them", err)
	}
	return st, err
}

func takeSnapshot(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) error {
	st, err := openExisting(ctx, getenv, stderr)
	if err != nil {
		return err
	}
	defer st.Close()
	snapshot, err := st.TakeSnapshot(ctx, store.OnDemand, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, snapshot.Name)
	return nil
}

func listSnapshots(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	dataDir := readSettings(getenv).dataDir
	snapshots, err := store.Snapshots(dataDir)
	if err != nil {
		return err
	}
	if len(snapshots) == 0 {
		fmt.Fprintf(stdout, "There are no Snapshots in %s.\n", filepath.Join(dataDir, "snapshots"))
		return nil
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tTAKEN\tSIZE\tNOTE")
	for _, s := range snapshots {
		note := ""
		var newer *store.NewerError
		if err := s.IsUsable(ctx, dataDir); errors.As(err, &newer) {
			note = "from a newer version of DFS"
		} else if errors.Is(err, store.ErrDamaged) {
			note = "damaged"
		} else if err != nil {
			note = err.Error()
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", s.Name, s.TakenAt.Format("2006-01-02 15:04:05 UTC"), size.Rounded(s.Size), note)
	}
	return table.Flush()
}

func restoreSnapshot(ctx context.Context, name string, getenv func(string) string, stdout io.Writer) error {
	done, err := store.Restore(ctx, readSettings(getenv).dataDir, name, time.Now)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("there is no Snapshot named %q; `dfs restore` lists them", name)
	}
	// Even if something has failed after that, somebody may look for it.
	if done.Before != "" {
		fmt.Fprintf(stdout, "The database from before is now the Snapshot %s.\n", done.Before)
	} else if done.Damaged != "" {
		fmt.Fprintf(stdout, "There can be no Snapshot of the database from before: %v.\nIt is kept as it was, as %s. DFS never deletes that.\n", done.Why, done.Damaged)
	}
	if done.Doubts != nil {
		fmt.Fprintf(stdout, "Note: %v.\n", done.Doubts)
	}
	if err != nil {
		return fmt.Errorf("restore %s: %w", name, err)
	}
	fmt.Fprintf(stdout, "%s has been restored. Start the server now. Everybody has to sign in again.\n"+
		"For 24 hours, it removes neither Expired Files nor abandoned Uploads.\n", name)
	return nil
}

func cleanContent(ctx context.Context, isDeletion bool, getenv func(string) string, stdout, stderr io.Writer) error {
	st, err := openExisting(ctx, getenv, stderr)
	if err != nil {
		return err
	}
	defer st.Close()
	found, err := st.FindUnrecorded(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Content without a record: %d (%s)\n", found.Number(), size.Rounded(found.Size))
	if found.Others > 0 {
		fmt.Fprintf(stdout, "Not from DFS, and left alone: %d\n", found.Others)
	}
	if found.Number() == 0 {
		return nil
	}
	if !isDeletion {
		fmt.Fprintln(stdout, "Nothing has been deleted. `dfs clean-content --delete` does that.")
		return nil
	}
	deleted, err := st.DeleteUnrecorded(found)
	fmt.Fprintf(stdout, "Deleted: %d (%s)\n", deleted.Number(), size.Rounded(deleted.Size))
	return err
}
