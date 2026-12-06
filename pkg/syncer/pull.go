package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/manifest"
	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/remoteindex"
)

// PullPort is the remote surface Pull needs: list the tree (to build the index)
// and stream file content. Satisfied by the kDrive API client's *FilesService.
type PullPort interface {
	remoteindex.Lister
	Downloader
}

// Remote is the full remote surface the CLI sync command needs for either
// direction (push or pull). The *FilesService satisfies it.
type Remote interface {
	FilesPort
	Downloader
}

// PullOptions configures a pull run.
type PullOptions struct {
	LocalRoot       string
	Jobs            int
	Force           bool
	DryRun          bool
	NoDelete        bool
	DeleteThreshold float64 // fraction of baseline; default 0.20 when zero
}

// Pull mirrors the remote folder rootID onto opts.LocalRoot, using the manifest
// at manifestPath as the baseline. It always builds a remote index. A download
// or a delete that would lose a locally-modified file (one that differs from
// the baseline) is skipped with a warning unless Force. In DryRun it prints the plan
// to out and changes nothing; otherwise it executes and saves the manifest.
func Pull(ctx context.Context, opts PullOptions, files PullPort, rootID int64, manifestPath string, out io.Writer) (PullResult, error) {
	idx, err := buildIndex(ctx, files, rootID)
	if err != nil {
		return PullResult{}, fmt.Errorf("remote index: %w", err)
	}
	m, err := loadManifest(manifestPath)
	if err != nil {
		return PullResult{}, err
	}
	local, err := WalkLocal(opts.LocalRoot)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return PullResult{}, fmt.Errorf("walk %s: %w", opts.LocalRoot, err)
		}
		local = nil // fresh pull into a not-yet-existing directory
	}

	firstRun := m.Len() == 0
	adopted := adoptSameSize(m, idx, local)
	items := PlanPull(idx, m)
	baseline := m.Len() // before filterDrift untracks the files it keeps
	if !opts.Force {
		items = filterDrift(items, indexLocal(local), m, out)
	}
	if opts.NoDelete {
		items = dropPullDeletes(items)
	}
	if err := GuardPullDeletes(items, baseline, opts.DeleteThreshold, opts.Force); err != nil {
		return PullResult{}, err
	}
	printAdopted(out, adopted, firstRun, opts.DryRun)
	if opts.DryRun {
		printPullPlan(out, items)
		return PullResult{}, nil
	}
	exec := NewPullExecutor(opts.LocalRoot, files)
	res := RunPull(ctx, items, exec, m, opts.Jobs, func() { _ = m.Save(manifestPath) })
	if err := m.Save(manifestPath); err != nil {
		return res, fmt.Errorf("save manifest: %w", err)
	}
	return res, nil
}

// indexLocal keys local files by their relative path.
func indexLocal(local []LocalFile) map[string]LocalFile {
	m := make(map[string]LocalFile, len(local))
	for _, f := range local {
		m[f.Rel] = f
	}
	return m
}

// filterDrift drops the items that would overwrite or delete a local file
// diverging from the manifest baseline (an unpushed local edit or an
// untracked file), warning on each. Items with no local file are kept.
func filterDrift(items []PullItem, localIdx map[string]LocalFile, m *manifest.Manifest, out io.Writer) []PullItem {
	kept := make([]PullItem, 0, len(items))
	for _, it := range items {
		if lf, exists := localIdx[it.Rel]; exists {
			e, tracked := m.Get(it.Rel)
			if !tracked || lf.Size != e.Size || lf.Mtime != e.LocalMtime {
				_, _ = fmt.Fprintf(out, "skip (local changed): %s\n", it.Rel)
				if it.Op == PullDeleteLocal {
					// Its remote id is in the trash now: untrack the file so
					// the next push uploads it as a new one.
					m.Delete(it.Rel)
				}
				continue
			}
		}
		kept = append(kept, it)
	}
	return kept
}

// adoptSameSize tracks the untracked local files that have the size of their
// remote twin, so a pull into a tree that is already there does not skip them
// on every run. A file of another size stays untracked: filterDrift keeps it.
// shortcut: the API has no content hash, so same size counts as same content.
func adoptSameSize(m *manifest.Manifest, idx map[string]remoteindex.Entry, local []LocalFile) []string {
	var adopted []string
	for _, f := range local {
		r, ok := idx[f.Rel]
		if _, tracked := m.Get(f.Rel); tracked || !ok || r.Size != f.Size {
			continue
		}
		m.Set(f.Rel, manifest.Entry{Size: r.Size, LocalMtime: f.Mtime, RemoteID: r.ID, RemoteMtime: r.Mtime})
		adopted = append(adopted, f.Rel)
	}
	return adopted
}

// printAdopted prints each adoption, as the content is not compared. A first
// run prints nothing: there, every same-size file is adopted.
func printAdopted(out io.Writer, adopted []string, firstRun, dryRun bool) {
	if firstRun {
		return
	}
	verb := "adopted"
	if dryRun {
		verb = "would adopt"
	}
	for _, rel := range adopted {
		_, _ = fmt.Fprintf(out, "%s (same size): %s\n", verb, rel)
	}
}

func dropPullDeletes(items []PullItem) []PullItem {
	kept := make([]PullItem, 0, len(items))
	for _, it := range items {
		if it.Op != PullDeleteLocal {
			kept = append(kept, it)
		}
	}
	return kept
}

func printPullPlan(out io.Writer, items []PullItem) {
	var down, del int
	for _, it := range items {
		switch it.Op {
		case PullDownload:
			down++
		case PullDeleteLocal:
			del++
		}
	}
	_, _ = fmt.Fprintf(out, "dry-run: %d to download, %d to delete locally\n", down, del)
	for _, it := range items {
		_, _ = fmt.Fprintf(out, "  %-13s %s\n", pullOpName(it.Op), it.Rel)
	}
}

func pullOpName(op PullOp) string {
	switch op {
	case PullDownload:
		return "download"
	case PullDeleteLocal:
		return "delete-local"
	default:
		return "?"
	}
}
