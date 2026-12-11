package queue

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/Chris-Alexander-Pop/co/internal/deps"
)

var projectKeyRe = regexp.MustCompile(`^[a-f0-9]{16,64}$`)

func validProjectKey(key string) bool {
	return projectKeyRe.MatchString(key)
}

// prepareStable copies the uploaded tree into a directory that survives the job
// and holds that directory's lock, plus the shared cache lock for cargo or go.
// The returned function releases the locks. target/ already in the work directory stays.
func (q *Queue) prepareStable(job *Job) (string, func(), error) {
	if !validProjectKey(job.ProjectKey) {
		return "", nil, fmt.Errorf("bad project key")
	}
	names := []string{"work-" + job.ProjectKey}
	if len(job.Build) > 0 {
		switch filepath.Base(job.Build[0]) {
		case "cargo":
			names = append(names, "cargo")
		case "go":
			names = append(names, "go")
		}
	}
	var held []func()
	release := func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i]()
		}
	}
	for _, name := range names {
		unlock, err := lockFile(deps.ServerLockFile(name))
		if err != nil {
			release()
			return "", nil, err
		}
		held = append(held, unlock)
	}
	work := filepath.Join(deps.WorkRoot(), job.ProjectKey)
	if err := syncIntoWork(q.SrcDir(job.ID), work); err != nil {
		release()
		return "", nil, err
	}
	return work, release, nil
}

func lockFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// syncIntoWork copies src onto dst. Files dst has and src does not are removed,
// except anything under target/, which is the incremental cache for this path.
func syncIntoWork(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	keep := map[string]bool{}
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if topName(rel) == "target" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		keep[rel] = true
		target := filepath.Join(dst, rel)
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return copyFile(path, target, info.Mode())
	})
	if err != nil {
		return err
	}
	var extra []string
	err = filepath.WalkDir(dst, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if topName(rel) == "target" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if keep[rel] {
			return nil
		}
		extra = append(extra, path)
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, path := range extra {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

func topName(rel string) string {
	if i := indexSep(rel); i >= 0 {
		return rel[:i]
	}
	return rel
}

func indexSep(rel string) int {
	for i := 0; i < len(rel); i++ {
		if rel[i] == os.PathSeparator {
			return i
		}
	}
	return -1
}
