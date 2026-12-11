// Package queue schedules builds onto the machine's CPUs.
// Strategy and command jobs run beside each other when their thread counts fit.
// AUR and makepkg compiles share leftover cores. pacman itself stays one call at a time.
package queue

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Chris-Alexander-Pop/co/internal/archive"
	"github.com/Chris-Alexander-Pop/co/internal/deps"
)

const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"

	KindMake     = "make"
	KindMakepkg  = "makepkg"
	KindAur      = "aur"
	KindStrategy = "strategy"
	KindCommand  = "command"

	// PullArtifact is the tarball of paths a strategy asked to bring back.
	PullArtifact = "pull.tar.gz"

	// keepFinished is how many completed job directories stay on disk.
	// Each one holds a log and any built packages, not the build tree.
	keepFinished = 8

	// maxPkgCompiles is how many AUR or makepkg jobs may compile at once.
	maxPkgCompiles = 4
)

type Job struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Name          string   `json:"name"`
	Jobs          int      `json:"jobs"`
	Position      int      `json:"position,omitempty"`
	Build         []string `json:"build,omitempty"`
	Pull          []string `json:"pull,omitempty"`
	KernelRelease string   `json:"kernelrelease,omitempty"`
	Source        string   `json:"source,omitempty"`
	// ProjectKey selects the stable work directory for a remote cargo or go build.
	// Empty means the job tree is deleted with the job, which is every build except those.
	ProjectKey string `json:"project_key,omitempty"`
	// Flex means Jobs is assigned when the job is admitted, not when it is submitted.
	// Parallel flex packages split the cores left after serial ones. A serial flex package reserves one core.
	Flex     bool   `json:"flex,omitempty"`
	Parallel bool   `json:"parallel,omitempty"`
	Reused   bool   `json:"reused,omitempty"`
	Status   string `json:"status"`
	// prepHeld is set while this package job is inside clone or dependency install.
	prepHeld bool
	// dropPrep ends the prep phase so other jobs can be admitted. Set by execute.
	dropPrep func()
	// syncRepos runs pacman -Syu once per quiet period. Set by execute.
	syncRepos func(logf func(string)) error
	Error     string    `json:"error,omitempty"`
	Created   time.Time `json:"created"`
	Started   time.Time `json:"started,omitempty"`
	Finished  time.Time `json:"finished,omitempty"`
}

// Runner builds one job. dir is the unpacked tree, empty for an AUR clone the runner creates.
type Runner func(job *Job, dir string, logf func(string)) error

// HostInfo is how full the builder is.
type HostInfo struct {
	CPUs    int `json:"cpus"`
	Busy    int `json:"busy"`
	Running int `json:"running"`
	Queued  int `json:"queued"`
}

type Queue struct {
	root   string
	runner Runner
	cpus   int

	mu         sync.Mutex
	order      []string
	jobs       map[string]*Job
	wait       chan struct{}
	seq        atomic.Uint64
	busy       int
	holding    bool
	prep       int
	pkgRunning int
	repoSynced bool
}

func New(root string, runner Runner) (*Queue, error) {
	return newQueue(root, runner, CPUCount(runtime.NumCPU(), os.Getenv("CO_CPUS")))
}

// CPUCount is the core budget. A CO_CPUS value between 1 and the machine
// size lowers it. Anything else leaves the machine size alone.
func CPUCount(detected int, raw string) int {
	if detected < 1 {
		detected = 1
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 || n > detected {
		return detected
	}
	return n
}

func newQueue(root string, runner Runner, cpus int) (*Queue, error) {
	if cpus < 1 {
		cpus = 1
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if runner == nil {
		runner = DefaultRunner
	}
	q := &Queue{
		root:   root,
		runner: runner,
		cpus:   cpus,
		jobs:   map[string]*Job{},
		wait:   make(chan struct{}, 1),
	}
	q.sweepStale()
	go q.loop()
	return q, nil
}

func (q *Queue) Host() HostInfo {
	q.mu.Lock()
	defer q.mu.Unlock()
	h := HostInfo{CPUs: q.cpus, Busy: q.busy}
	for _, job := range q.jobs {
		switch job.Status {
		case StatusRunning:
			h.Running++
		case StatusQueued:
			h.Queued++
		}
	}
	return h
}

func (q *Queue) loop() {
	for {
		if !q.startReady() {
			<-q.wait
		}
	}
}

// startReady admits every job that fits in one step, then starts them.
// Package jobs in that step are marked running before any of them reaches pacman.
func (q *Queue) startReady() bool {
	q.mu.Lock()
	jobs := q.admit()
	q.mu.Unlock()
	if len(jobs) == 0 {
		return false
	}
	for _, job := range jobs {
		go q.execute(job)
	}
	return true
}

// exclusive is a command job. Two of those share one cargo home, so they do not overlap.
// AUR and makepkg compiles are not exclusive. Their pacman calls take deps.WithPacman instead.
func exclusive(kind string) bool {
	return kind == KindCommand
}

func packageKind(kind string) bool {
	return kind == KindAur || kind == KindMakepkg
}

func (q *Queue) execute(job *Job) {
	if packageKind(job.Kind) {
		job.syncRepos = q.ensureRepos
		job.dropPrep = func() { q.releasePrep(job) }
		defer q.releasePrep(job)
	}
	dir := filepath.Join(q.root, job.ID, "src")
	logPath := filepath.Join(q.root, job.ID, "log")
	logf := func(line string) {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		fmt.Fprintln(f, line)
		f.Close()
	}
	if job.ProjectKey != "" {
		work, unlock, err := q.prepareStable(job)
		if err != nil {
			q.finishJob(job, logf, "", err)
			return
		}
		defer unlock()
		dir = work
	}
	err := q.runner(job, dir, logf)
	var release string
	if err == nil && job.Kind == KindStrategy {
		release = readKernelRelease(dir)
		if len(job.Pull) > 0 {
			if perr := q.stagePull(job); perr != nil {
				err = perr
			}
		}
	}
	if err == nil && job.Kind == KindCommand {
		if perr := q.stageCommandOutputs(job, dir); perr != nil {
			err = perr
		}
	}
	q.finishJob(job, logf, release, err)
}

// finishJob records the result and deletes the uploaded tree. A stable work directory is left in place.
func (q *Queue) finishJob(job *Job, logf func(string), release string, err error) {
	if cerr := q.releaseWork(job.ID); cerr != nil {
		logf("cleanup: " + cerr.Error())
	}
	q.mu.Lock()
	job.KernelRelease = release
	job.Finished = time.Now()
	q.busy -= job.Jobs
	if q.busy < 0 {
		q.busy = 0
	}
	if exclusive(job.Kind) {
		q.holding = false
	}
	if job.prepHeld {
		job.prepHeld = false
		if q.prep > 0 {
			q.prep--
		}
	}
	if packageKind(job.Kind) {
		if q.pkgRunning > 0 {
			q.pkgRunning--
		}
		if q.pkgRunning == 0 {
			q.repoSynced = false
		}
	}
	if err != nil {
		job.Status = StatusFailed
		job.Error = err.Error()
		logf(err.Error())
	} else {
		job.Status = StatusSucceeded
	}
	q.mu.Unlock()
	q.pruneFinished()
	q.wake()
}

func (q *Queue) wake() {
	select {
	case q.wait <- struct{}{}:
	default:
	}
}

// SubmitAur enqueues a package the runner will clone from the AUR.
// A package that is already queued or running is returned as-is.
// The job reserves every core, which is the single-package path tests and
// older callers use. A wave of packages uses SubmitAurBatch.
func (q *Queue) SubmitAur(name string) *Job {
	job := q.newJob(KindAur, name, 0)
	if existing := q.claim(job); existing != nil {
		return existing
	}
	q.release(job)
	return job
}

// AurBuild is one package in a wave. Parallel is false when the PKGBUILD
// build function does not run a parallel build system.
type AurBuild struct {
	Name     string `json:"name"`
	Parallel bool   `json:"parallel"`
}

// SubmitAurBatch enqueues every package before the scheduler is woken,
// so the cores are split across the wave instead of the first package taking all of them.
// A name that is already queued or running is returned with Reused set.
func (q *Queue) SubmitAurBatch(pkgs []AurBuild) ([]*Job, error) {
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("no packages")
	}
	for _, p := range pkgs {
		if p.Name == "" || strings.Contains(p.Name, "/") {
			return nil, fmt.Errorf("bad package name")
		}
	}
	q.mu.Lock()
	var out []*Job
	var created []*Job
	for _, p := range pkgs {
		job := q.newJob(KindAur, p.Name, 0)
		job.Flex = true
		job.Parallel = p.Parallel
		job.Jobs = 0
		if existing := q.findSame(job); existing != nil {
			cp := *existing
			cp.Reused = true
			out = append(out, &cp)
			continue
		}
		q.jobs[job.ID] = job
		q.order = append(q.order, job.ID)
		created = append(created, job)
		cp := *job
		out = append(out, &cp)
	}
	q.mu.Unlock()
	for _, job := range created {
		_ = os.MkdirAll(filepath.Join(q.root, job.ID), 0o755)
	}
	if len(created) > 0 {
		q.wake()
	}
	return out, nil
}

// SubmitTree unpacks the archive, then enqueues the job so the worker cannot start early.
// The same tree and kind returns the job already queued, running, or finished.
func (q *Queue) SubmitTree(kind, name string, jobs int, tarGz []byte) (*Job, error) {
	if kind != KindMake && kind != KindMakepkg {
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	job := q.newJob(kind, name, jobs)
	return q.submitArchive(job, tarGz)
}

// SubmitStrategy unpacks the tree, then enqueues the build commands.
// The same tree, commands, and pull list returns the existing job.
func (q *Queue) SubmitStrategy(name string, jobs int, build, pull []string, tarGz []byte) (*Job, error) {
	if len(build) == 0 {
		return nil, fmt.Errorf("strategy has no build commands")
	}
	for _, p := range pull {
		if _, err := cleanRel(p); err != nil {
			return nil, err
		}
	}
	job := q.newJob(KindStrategy, name, jobs)
	job.Build = append([]string(nil), build...)
	job.Pull = append([]string(nil), pull...)
	return q.submitArchive(job, tarGz)
}

// SubmitCommand unpacks the tree and runs argv on the builder.
// The same tree and argv returns the job already queued, running, or finished.
func (q *Queue) SubmitCommand(name string, jobs int, argv []string, tarGz []byte) (*Job, error) {
	return q.SubmitCommandProject(name, jobs, argv, "", tarGz)
}

// SubmitCommandProject is SubmitCommand with a stable work directory.
// An empty projectKey keeps the old behavior: the tree is deleted when the job finishes.
func (q *Queue) SubmitCommandProject(name string, jobs int, argv []string, projectKey string, tarGz []byte) (*Job, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, fmt.Errorf("no command")
	}
	if projectKey != "" && !validProjectKey(projectKey) {
		return nil, fmt.Errorf("bad project key")
	}
	job := q.newJob(KindCommand, name, jobs)
	job.Build = append([]string(nil), argv...)
	job.ProjectKey = projectKey
	return q.submitArchive(job, tarGz)
}

// submitArchive records the tree, unpacks it, then lets the worker start.
// A matching job is returned without unpacking over it.
func (q *Queue) submitArchive(job *Job, tarGz []byte) (*Job, error) {
	id, err := archive.ContentID(bytes.NewReader(tarGz))
	if err != nil {
		return nil, fmt.Errorf("tree: %w", err)
	}
	job.Source = id
	if existing := q.claim(job); existing != nil {
		return existing, nil
	}
	dir := filepath.Join(q.root, job.ID, "src")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		q.fail(job, err)
		return nil, err
	}
	if err := archive.Unpack(bytes.NewReader(tarGz), dir); err != nil {
		q.fail(job, err)
		return nil, err
	}
	q.release(job)
	return job, nil
}

// claim keeps job when nothing identical is already queued, running, or finished.
// The match is returned with Reused set, and its tree is left alone.
func (q *Queue) claim(job *Job) *Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	if existing := q.findSame(job); existing != nil {
		cp := *existing
		cp.Reused = true
		return &cp
	}
	q.jobs[job.ID] = job
	return nil
}

// findSame expects q.mu to be held. A failed job does not match, so it can be submitted again.
func (q *Queue) findSame(job *Job) *Job {
	var hit *Job
	for _, cur := range q.jobs {
		if cur.ID == job.ID || !sameWork(cur, job) {
			continue
		}
		switch cur.Status {
		case StatusRunning:
			return cur
		case StatusQueued:
			if hit == nil || hit.Status != StatusQueued {
				hit = cur
			}
		case StatusSucceeded:
			if job.Kind == KindAur {
				continue
			}
			if hit == nil || (hit.Status == StatusSucceeded && cur.Created.After(hit.Created)) {
				hit = cur
			}
		}
	}
	return hit
}

func sameWork(cur, job *Job) bool {
	if cur.Kind != job.Kind || cur.Name != job.Name || cur.ProjectKey != job.ProjectKey {
		return false
	}
	if cur.Kind == KindAur {
		return true
	}
	if cur.Source == "" || cur.Source != job.Source {
		return false
	}
	return slices.Equal(cur.Build, job.Build) && slices.Equal(cur.Pull, job.Pull)
}

// release lets the worker start a job that claim already recorded.
func (q *Queue) release(job *Job) {
	q.mu.Lock()
	q.order = append(q.order, job.ID)
	q.mu.Unlock()
	_ = os.MkdirAll(filepath.Join(q.root, job.ID), 0o755)
	q.wake()
}

func (q *Queue) fail(job *Job, err error) {
	q.mu.Lock()
	job.Status = StatusFailed
	job.Error = err.Error()
	job.Finished = time.Now()
	q.mu.Unlock()
}

func (q *Queue) newJob(kind, name string, jobs int) *Job {
	if q.cpus < 1 {
		q.cpus = 1
	}
	if jobs <= 0 || jobs > q.cpus {
		jobs = q.cpus
	}
	return &Job{
		ID:      fmt.Sprintf("%d", q.seq.Add(1)),
		Kind:    kind,
		Name:    name,
		Jobs:    jobs,
		Status:  StatusQueued,
		Created: time.Now(),
	}
}

func (q *Queue) push(job *Job) {
	q.mu.Lock()
	q.jobs[job.ID] = job
	q.order = append(q.order, job.ID)
	q.mu.Unlock()
	os.MkdirAll(filepath.Join(q.root, job.ID), 0o755)
	q.wake()
}

func (q *Queue) Get(id string) (*Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	job, ok := q.jobs[id]
	if !ok {
		return nil, false
	}
	cp := *job
	return &cp, true
}

func (q *Queue) List() []*Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	pos := map[string]int{}
	for i, id := range q.order {
		pos[id] = i + 1
	}
	var out []*Job
	for _, job := range q.jobs {
		cp := *job
		cp.Position = pos[job.ID]
		out = append(out, &cp)
	}
	return out
}

func (q *Queue) LogPath(id string) string {
	return filepath.Join(q.root, id, "log")
}

func (q *Queue) SrcDir(id string) string {
	return filepath.Join(q.root, id, "src")
}

func (q *Queue) artifactDir(id string) string {
	return filepath.Join(q.root, id, "artifacts")
}

// ArtifactPaths lists built packages for a job. After cleanup they live
// beside the log, not in the build tree.
func (q *Queue) ArtifactPaths(id string) ([]string, error) {
	art := q.artifactDir(id)
	if st, err := os.Stat(art); err == nil && st.IsDir() {
		return Packages(art)
	}
	return Packages(q.SrcDir(id))
}

// ArtifactFile returns the package path, or an empty string when it is not there.
func (q *Queue) ArtifactFile(id, name string) string {
	art := filepath.Join(q.artifactDir(id), name)
	if st, err := os.Stat(art); err == nil && !st.IsDir() {
		return art
	}
	src := filepath.Join(q.SrcDir(id), name)
	if st, err := os.Stat(src); err == nil && !st.IsDir() {
		return src
	}
	return ""
}

// releaseWork moves built packages next to the log and deletes the build tree.
func (q *Queue) releaseWork(id string) error {
	src := q.SrcDir(id)
	if _, err := os.Stat(src); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	pkgs, err := Packages(src)
	if err != nil {
		return err
	}
	if len(pkgs) > 0 {
		art := q.artifactDir(id)
		if err := os.MkdirAll(art, 0o755); err != nil {
			return err
		}
		for _, p := range pkgs {
			if err := os.Rename(p, filepath.Join(art, filepath.Base(p))); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(src)
}

func cleanRel(p string) (string, error) {
	if p == "" || filepath.IsAbs(p) {
		return "", fmt.Errorf("bad pull path %q", p)
	}
	c := filepath.Clean(p)
	if c == ".." || strings.HasPrefix(c, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("bad pull path %q", p)
	}
	return c, nil
}

func readKernelRelease(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "Makefile")); err != nil {
		return ""
	}
	cmd := exec.Command("make", "-s", "kernelrelease")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// stagePull packs the strategy's pull paths next to the log, before the tree is deleted.
func (q *Queue) stagePull(job *Job) error {
	src := q.SrcDir(job.ID)
	if err := os.MkdirAll(q.artifactDir(job.ID), 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(q.artifactDir(job.ID), PullArtifact))
	if err != nil {
		return err
	}
	var rels []string
	for _, p := range job.Pull {
		c, err := cleanRel(p)
		if err != nil {
			f.Close()
			return err
		}
		rels = append(rels, c)
	}
	packErr := archive.PackPaths(src, rels, f)
	closeErr := f.Close()
	if packErr != nil {
		return packErr
	}
	return closeErr
}

// sweepStale drops build trees left behind by a crashed process, then
// trims old job directories.
func (q *Queue) sweepStale() {
	entries, err := os.ReadDir(q.root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		_ = os.RemoveAll(filepath.Join(q.root, e.Name(), "src"))
	}
	q.pruneFinished()
}

func (q *Queue) pruneFinished() {
	active := map[string]bool{}
	q.mu.Lock()
	for id, job := range q.jobs {
		if job.Status == StatusQueued || job.Status == StatusRunning {
			active[id] = true
		}
	}
	q.mu.Unlock()

	entries, err := os.ReadDir(q.root)
	if err != nil {
		return
	}
	type item struct {
		name string
		mod  time.Time
	}
	var finished []item
	for _, e := range entries {
		if !e.IsDir() || active[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		finished = append(finished, item{e.Name(), info.ModTime()})
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].mod.After(finished[j].mod)
	})
	if len(finished) <= keepFinished {
		return
	}
	for _, it := range finished[keepFinished:] {
		_ = os.RemoveAll(filepath.Join(q.root, it.name))
		q.mu.Lock()
		delete(q.jobs, it.name)
		q.mu.Unlock()
	}
}

// DefaultRunner runs make or makepkg. AUR jobs are cloned into dir first.
func DefaultRunner(job *Job, dir string, logf func(string)) error {
	switch job.Kind {
	case KindAur:
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		cmd := exec.Command("git", "clone", "--depth", "1", "https://aur.archlinux.org/"+job.Name+".git", dir)
		if err := runLogged(cmd, logf); err != nil {
			return fmt.Errorf("clone %s: %w", job.Name, err)
		}
		return runMakepkg(job, dir, logf)
	case KindMakepkg:
		return runMakepkg(job, dir, logf)
	case KindMake:
		cmd := exec.Command("make", fmt.Sprintf("-j%d", job.Jobs))
		cmd.Dir = dir
		cmd.Env = buildEnv(job.Jobs)
		return runLogged(cmd, logf)
	case KindStrategy:
		for _, line := range job.Build {
			cmd := exec.Command("bash", "-c", line)
			cmd.Dir = dir
			cmd.Env = buildEnv(job.Jobs)
			if err := runLogged(cmd, logf); err != nil {
				return fmt.Errorf("%s: %w", line, err)
			}
		}
		return nil
	case KindCommand:
		return runCommand(job, dir, logf)
	default:
		return fmt.Errorf("unknown kind %s", job.Kind)
	}
}

func buildEnv(jobs int) []string {
	n := fmt.Sprintf("%d", jobs)
	path := os.Getenv("PATH")
	prefix := filepath.Join(deps.CargoHome, "bin")
	if !strings.Contains(path, prefix) {
		path = prefix + string(os.PathListSeparator) + path
	}
	return deps.MergeEnv(os.Environ(), map[string]string{
		"PATH":                       path,
		"RUSTUP_HOME":                deps.RustupHome,
		"CARGO_HOME":                 deps.CargoHome,
		"GOPATH":                     deps.GoPath,
		"GOCACHE":                    deps.GoCacheDir(),
		"GOMODCACHE":                 deps.GoModCacheDir(),
		"CO_JOBS":                    n,
		"MAKEFLAGS":                  "-j" + n,
		"NINJAFLAGS":                 "-j" + n,
		"CMAKE_BUILD_PARALLEL_LEVEL": n,
		"CARGO_BUILD_JOBS":           n,
		"CCACHE_DIR":                 "/var/cache/ccache",
		"CCACHE_MAXSIZE":             "20G",
	})
}

func runMakepkg(job *Job, dir string, logf func(string)) error {
	// --syncdeps installs against whatever is already in the container.
	// Refreshing the database alone pulls a new library out from under a
	// package that still requires the old soname, and skipping the refresh
	// 404s on files the mirrors have replaced. Upgrade first, once per quiet period.
	n := fmt.Sprintf("%d", job.Jobs)
	env := "export CO_JOBS=" + n + " MAKEFLAGS=-j" + n + " NINJAFLAGS=-j" + n + " CMAKE_BUILD_PARALLEL_LEVEL=" + n + " CCACHE_DIR=/var/cache/ccache CCACHE_MAXSIZE=20G; "
	_ = exec.Command("chown", "-R", "builder:builder", dir).Run()
	prepErr := deps.WithPacman(func() error {
		if job.syncRepos != nil {
			if err := job.syncRepos(logf); err != nil {
				return fmt.Errorf("pacman -Syu: %w", err)
			}
		} else if err := syncRepos(logf); err != nil {
			return fmt.Errorf("pacman -Syu: %w", err)
		}
		cmd := exec.Command("su", "-s", "/bin/bash", "builder", "-c", env+"makepkg -f --noconfirm --syncdeps --nobuild")
		cmd.Dir = dir
		return runLogged(cmd, logf)
	})
	if job.dropPrep != nil {
		job.dropPrep()
	}
	if prepErr != nil {
		return prepErr
	}
	// makepkg does not install without -i; a missing runtime dep must not throw away a finished package.
	// The client pulls the file and installs it. pacman -U here is only so the
	// next package on this builder can depend on it.
	cmd := exec.Command("su", "-s", "/bin/bash", "builder", "-c", env+"makepkg -f --noconfirm --noextract --noprepare --holdver")
	cmd.Dir = dir
	buildErr := runLogged(cmd, logf)
	pkgs, err := Packages(dir)
	if err != nil {
		return err
	}
	if err := builtEnough(buildErr, pkgs); err != nil {
		return err
	}
	return deps.WithPacman(func() error {
		args := append([]string{"-U", "--noconfirm"}, pkgs...)
		install := exec.Command("pacman", args...)
		install.Dir = dir
		if ierr := runLogged(install, logf); ierr != nil {
			logf("builder install failed: " + ierr.Error())
		}
		return nil
	})
}

// builtEnough keeps a finished package file even when makepkg's own install step failed.
func builtEnough(buildErr error, pkgs []string) error {
	if len(pkgs) > 0 {
		return nil
	}
	if buildErr != nil {
		return buildErr
	}
	return fmt.Errorf("makepkg produced no packages")
}

func syncRepos(logf func(string)) error {
	cmd := exec.Command("pacman", "-Syu", "--noconfirm")
	return runLogged(cmd, logf)
}

func runLogged(cmd *exec.Cmd, logf func(string)) error {
	r, w := io.Pipe()
	cmd.Stdout = w
	cmd.Stderr = w
	done := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				logf(string(buf[:n]))
			}
			if err != nil {
				close(done)
				return
			}
		}
	}()
	err := cmd.Run()
	w.Close()
	<-done
	return err
}

// Packages lists built package tarballs under dir.
func Packages(dir string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.pkg.tar.*"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range matches {
		if filepath.Base(m) == "" {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}
