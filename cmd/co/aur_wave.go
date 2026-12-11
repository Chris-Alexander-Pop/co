package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Chris-Alexander-Pop/co/internal/aur"
	"github.com/Chris-Alexander-Pop/co/internal/client"
	"github.com/Chris-Alexander-Pop/co/internal/queue"
	"github.com/Chris-Alexander-Pop/co/internal/ui"
)

// queueInstall builds every dependency-ready package base at once.
// A base that depends on another base in this run waits until that dependency
// is installed on the builder and on this machine.
func queueInstall(cli *client.Client, names []string, versions map[string]string) error {
	info, err := aur.Info(names)
	if err != nil {
		return err
	}
	names, info, err = aur.WithDeps(names, info, aur.Info, repoSatisfies)
	if err != nil {
		return err
	}
	order, deps := aur.BaseGraph(names, info)
	ui.Step("queue %s", fmt.Sprint(order))
	dir, err := os.MkdirTemp("", "co-aur-")
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			os.RemoveAll(dir)
		}
	}()

	parallel := classifyBases(order)
	done := map[string]bool{}
	failed := map[string]bool{}
	dropped := map[string]bool{}
	submitted := map[string]bool{}
	watching := map[string]string{}
	tried := map[string]bool{}
	var stopped error
	stopSubmit := false

	for {
		if !stopSubmit {
			var batch []queue.AurBuild
			for _, base := range aur.Ready(order, deps, done) {
				if submitted[base] || failed[base] || dropped[base] {
					continue
				}
				paths, ok, rerr := reuseAur(cli, base, versions[base], filepath.Join(dir, base))
				if rerr != nil {
					return rerr
				}
				if ok {
					tried[base] = true
					if ierr := finishLocal(cli, base, paths, dir, tried); ierr != nil {
						noteFailure(dir, &cleanup, &stopSubmit, &stopped, base, ierr, deps, failed, dropped)
						if stopSubmit {
							batch = nil
							break
						}
						continue
					}
					done[base] = true
					continue
				}
				batch = append(batch, queue.AurBuild{Name: base, Parallel: parallel[base]})
			}
			if len(batch) > 0 {
				ui.Step("build %s", joinBases(batch))
				jobs, serr := cli.SubmitAurBatch(batch)
				if serr != nil {
					return serr
				}
				if len(jobs) != len(batch) {
					return fmt.Errorf("queue returned %d jobs for %d packages", len(jobs), len(batch))
				}
				for i, job := range jobs {
					base := batch[i].Name
					submitted[base] = true
					tried[base] = true
					watching[job.ID] = base
					noteSame(&job)
				}
			}
		}
		if len(watching) == 0 {
			if stopSubmit || !waveHasWork(order, deps, done, failed, dropped, submitted) {
				break
			}
			continue
		}
		job, werr := followAny(cli, watchIDs(watching))
		if job == nil {
			return werr
		}
		base := watching[job.ID]
		delete(watching, job.ID)
		paths, dlErr := downloadPkgs(cli, job.ID, filepath.Join(dir, base))
		if len(paths) == 0 {
			buildErr := werr
			if buildErr == nil {
				buildErr = dlErr
			}
			if buildErr == nil {
				buildErr = fmt.Errorf("%s produced no packages", base)
			}
			noteFailure(dir, &cleanup, &stopSubmit, &stopped, base, buildErr, deps, failed, dropped)
			continue
		}
		if werr != nil {
			ui.Info("builder reported %s: %v", base, werr)
			ui.Info("pulled %d package file(s) anyway", len(paths))
		}
		if ierr := finishLocal(cli, base, paths, dir, tried); ierr != nil {
			noteFailure(dir, &cleanup, &stopSubmit, &stopped, base, ierr, deps, failed, dropped)
			continue
		}
		done[base] = true
	}
	return stopped
}

func finishLocal(cli *client.Client, base string, paths []string, dir string, tried map[string]bool) error {
	return installWithAURDeps(cli, base, paths, dir, tried)
}

// noteFailure asks whether to skip a failed base. Skipping drops its dependents.
// Refusing stops new submits and keeps packages already downloaded.
func noteFailure(dir string, cleanup *bool, stopSubmit *bool, stopped *error, base string, buildErr error, deps map[string][]string, failed, dropped map[string]bool) {
	failed[base] = true
	if askSkipFailed(base, buildErr) {
		for _, name := range aur.Downstream(base, deps) {
			dropped[name] = true
		}
		return
	}
	*stopSubmit = true
	*cleanup = false
	ui.Info("packages left in %s", dir)
	if *stopped == nil {
		*stopped = buildErr
	}
}

func waveHasWork(order []string, deps map[string][]string, done, failed, dropped, submitted map[string]bool) bool {
	for _, base := range aur.Ready(order, deps, done) {
		if failed[base] || dropped[base] || submitted[base] {
			continue
		}
		return true
	}
	return false
}

func watchIDs(watching map[string]string) map[string]bool {
	out := map[string]bool{}
	for id := range watching {
		out[id] = true
	}
	return out
}

func joinBases(batch []queue.AurBuild) string {
	names := make([]string, len(batch))
	for i, p := range batch {
		names[i] = p.Name
	}
	return strings.Join(names, " ")
}

func classifyBases(bases []string) map[string]bool {
	out := make([]bool, len(bases))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, base := range bases {
		wg.Add(1)
		go func(i int, base string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = aur.ParallelPackage(base)
		}(i, base)
	}
	wg.Wait()
	m := map[string]bool{}
	for i, base := range bases {
		m[base] = out[i]
	}
	return m
}
