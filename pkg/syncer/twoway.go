package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/stillsource/kdrive-fuse/pkg/infrastructure/remoteindex"
)

// TwoWayOptions configures a two-way sync run.
type TwoWayOptions struct {
	LocalRoot       string
	Jobs            int
	Force           bool
	DryRun          bool
	NoDelete        bool // when true, suppress all deletions on both sides
	DeleteThreshold float64
}

// TwoWayResult summarizes a two-way run.
type TwoWayResult struct {
	Pushed    int
	Pulled    int
	Conflicts int
	Failed    int
}

// TwoWay reconciles opts.LocalRoot and the remote folder rootID in one pass:
// non-conflicting changes are applied in their direction; a file changed on both
// sides is reported as a conflict and left untouched. Deletions on each direction
// are subject to the deletion guard. In DryRun it prints the plan and changes
// nothing. An untracked path that exists on both sides with the same size is
// taken as already synced, on every run; with a different size it is reported
// as a conflict rather than letting one side silently win.
//
// Note: --assume-new, --refresh, and --detect-moves do not apply to two-way sync.
func TwoWay(ctx context.Context, opts TwoWayOptions, files Remote, rootID int64, manifestPath string, out io.Writer) (TwoWayResult, error) {
	idx, err := buildIndex(ctx, files, rootID)
	if err != nil {
		return TwoWayResult{}, fmt.Errorf("remote index: %w", err)
	}
	m, err := loadManifest(manifestPath)
	if err != nil {
		return TwoWayResult{}, err
	}
	local, err := WalkLocal(opts.LocalRoot)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return TwoWayResult{}, fmt.Errorf("walk %s: %w", opts.LocalRoot, err)
		}
		local = nil
	}
	// A file new on both sides with the same size is taken as in sync; a
	// differing size stays a conflict, so neither side silently wins. Each
	// adoption is printed, as the content is not compared; not on a first run,
	// where every file would be.
	firstRun := m.Len() == 0
	adopted := adoptSameSize(m, idx, local)
	healZeroRemoteIDs(m, idx)
	plan := PlanTwoWay(local, idx, m)
	if opts.NoDelete {
		plan.Push = dropDeletes(plan.Push)
		plan.Pull = dropPullDeletes(plan.Pull)
	}
	for _, rel := range plan.Conflicts {
		_, _ = fmt.Fprintf(out, "conflict (changed on both sides, skipped): %s\n", rel)
	}
	if err := GuardDeletes(plan.Push, m.Len(), opts.DeleteThreshold, opts.Force); err != nil {
		return TwoWayResult{}, err
	}
	if err := GuardPullDeletes(plan.Pull, m.Len(), opts.DeleteThreshold, opts.Force); err != nil {
		return TwoWayResult{}, err
	}
	if !firstRun {
		verb := "adopted"
		if opts.DryRun {
			verb = "would adopt"
		}
		for _, rel := range adopted {
			_, _ = fmt.Fprintf(out, "%s (same size): %s\n", verb, rel)
		}
	}
	if opts.DryRun {
		printTwoWayPlan(out, plan)
		return TwoWayResult{Conflicts: len(plan.Conflicts)}, nil
	}
	checkpoint := func() { _ = m.Save(manifestPath) }
	resolver := remoteindex.NewResolver(files, files, rootID)
	pushExec := NewPushExecutor(opts.LocalRoot, resolver, files, files, files, files, files)
	pullExec := NewPullExecutor(opts.LocalRoot, files)
	pullRes := RunPull(ctx, plan.Pull, pullExec, m, opts.Jobs, checkpoint)
	pushRes := RunPush(ctx, plan.Push, pushExec, m, opts.Jobs, checkpoint)
	if err := m.Save(manifestPath); err != nil {
		return TwoWayResult{}, fmt.Errorf("save manifest: %w", err)
	}
	return TwoWayResult{
		Pushed:    pushRes.Uploaded + pushRes.Overwritten + pushRes.Deleted,
		Pulled:    pullRes.Downloaded + pullRes.Deleted,
		Conflicts: len(plan.Conflicts),
		Failed:    pushRes.Failed + pullRes.Failed,
	}, nil
}

func printTwoWayPlan(out io.Writer, p TwoWayPlan) {
	_, _ = fmt.Fprintf(out, "dry-run: %d to push, %d to pull, %d conflicts\n", len(p.Push), len(p.Pull), len(p.Conflicts))
	for _, it := range p.Push {
		_, _ = fmt.Fprintf(out, "  push %-9s %s\n", opName(it.Op), it.Rel)
	}
	for _, it := range p.Pull {
		_, _ = fmt.Fprintf(out, "  pull %-13s %s\n", pullOpName(it.Op), it.Rel)
	}
}
