package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type commitSplitGroup struct {
	Name      string   `json:"name"`
	Files     []string `json:"files"`
	DependsOn []string `json:"depends_on,omitempty"`
}

type commitSplitPlan struct {
	Digest string             `json:"digest"`
	Groups []commitSplitGroup `json:"groups"`
}

func buildCommitSplitPlan(files []string) commitSplitPlan {
	groups := map[string][]string{}
	for _, f := range files {
		dir := filepath.ToSlash(filepath.Dir(f))
		groups[dir] = append(groups[dir], f)
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	p := commitSplitPlan{}
	for _, k := range keys {
		sort.Strings(groups[k])
		p.Groups = append(p.Groups, commitSplitGroup{Name: k, Files: groups[k]})
	}
	return p
}

func validateCommitSplitPlan(p commitSplitPlan, staged []string) ([]commitSplitGroup, error) {
	want := map[string]bool{}
	for _, f := range staged {
		want[f] = true
	}
	seen, names := map[string]bool{}, map[string]bool{}
	for _, g := range p.Groups {
		if len(g.Files) == 0 || strings.TrimSpace(g.Name) == "" || names[g.Name] {
			return nil, fmt.Errorf("empty or duplicate group %q", g.Name)
		}
		names[g.Name] = true
		for _, f := range g.Files {
			if !want[f] {
				return nil, fmt.Errorf("unstaged path %q", f)
			}
			if seen[f] {
				return nil, fmt.Errorf("overlapping path %q", f)
			}
			seen[f] = true
		}
	}
	for f := range want {
		if !seen[f] {
			return nil, fmt.Errorf("plan omits staged path %q", f)
		}
	}
	by := map[string]commitSplitGroup{}
	for _, g := range p.Groups {
		by[g.Name] = g
		for _, d := range g.DependsOn {
			if !names[d] {
				return nil, fmt.Errorf("unknown dependency %q", d)
			}
		}
	}
	order := []commitSplitGroup{}
	visiting, done := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(n string) error {
		if visiting[n] {
			return fmt.Errorf("dependency cycle at %q", n)
		}
		if done[n] {
			return nil
		}
		visiting[n] = true
		ds := append([]string(nil), by[n].DependsOn...)
		sort.Strings(ds)
		for _, d := range ds {
			if e := visit(d); e != nil {
				return e
			}
		}
		visiting[n] = false
		done[n] = true
		order = append(order, by[n])
		return nil
	}
	keys := make([]string, 0, len(names))
	for n := range names {
		keys = append(keys, n)
	}
	sort.Strings(keys)
	for _, n := range keys {
		if e := visit(n); e != nil {
			return nil, e
		}
	}
	return order, nil
}

func readCommitSplitPlan(path string) (commitSplitPlan, error) {
	f, err := os.Open(path)
	if err != nil {
		return commitSplitPlan{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 4<<20))
	dec.DisallowUnknownFields()
	var plan commitSplitPlan
	if err := dec.Decode(&plan); err != nil {
		return plan, fmt.Errorf("decode split plan: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return plan, fmt.Errorf("unexpected data after split plan")
	}
	return plan, nil
}

func runSplitCommit(opts commitCommandOptions) error {
	if opts.squashBase != "" || opts.exclusive || len(opts.paths)+len(opts.filesToStage) > 0 || opts.useGraft {
		return fmt.Errorf("commit splitting uses only the existing Git index and cannot be combined with paths, staging or squash")
	}
	if opts.splitApply && (!opts.yes || opts.dryRun || opts.splitPlan == "") {
		return fmt.Errorf("--split-apply requires --split-plan and --yes without --dry-run")
	}
	state, err := detectRepoOpState()
	if err != nil {
		return err
	}
	if state.Kind != opNone {
		return fmt.Errorf("finish the current Git operation before splitting commits")
	}
	staged, err := listStagedFiles()
	if err != nil {
		return err
	}
	if len(staged) == 0 {
		return fmt.Errorf("no staged files to split")
	}
	metadata, err := collectStagedChangeMetadata(nil)
	if err != nil {
		return err
	}
	plan := buildCommitSplitPlan(staged)
	plan.Digest = metadata.Digest
	if opts.splitPlan != "" {
		plan, err = readCommitSplitPlan(opts.splitPlan)
		if err != nil {
			return err
		}
		if plan.Digest != metadata.Digest {
			return fmt.Errorf("the staged diff changed since the split proposal; regenerate it with --split")
		}
	}
	plan.Groups, err = validateCommitSplitPlan(plan, staged)
	if err != nil {
		return err
	}
	if !opts.splitApply {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(plan)
	}
	// Pin each scoped diff before the first commit. A hook can change a
	// later group while an earlier commit is in progress.
	digests := make([]string, len(plan.Groups))
	for i, g := range plan.Groups {
		m, err := collectStagedChangeMetadata(g.Files)
		if err != nil {
			return err
		}
		digests[i] = m.Digest
	}
	check, err := collectStagedChangeMetadata(nil)
	if err != nil {
		return err
	}
	if check.Digest != plan.Digest {
		return fmt.Errorf("staged diff changed while checking groups")
	}
	push := opts.push
	opts.push = false
	for i, g := range plan.Groups {
		opts.paths = g.Files
		opts.approvedDigest = digests[i]
		if err := commitStagedGroup(opts, state); err != nil {
			return fmt.Errorf("split stopped at %q after %d commits, no push: %w", g.Name, i, err)
		}
	}
	if push {
		return pushChanges(opts.compactOutput, false)
	}
	return nil
}
