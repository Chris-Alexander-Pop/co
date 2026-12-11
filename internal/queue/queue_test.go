package queue

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Chris-Alexander-Pop/co/internal/archive"
)

func TestSerialOrder(t *testing.T) {
	dir := t.TempDir()
	var ran []string
	done := make(chan struct{})
	q, err := New(dir, func(job *Job, _ string, _ func(string)) error {
		ran = append(ran, job.Name)
		if len(ran) == 2 {
			close(done)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	q.SubmitAur("first")
	q.SubmitAur("second")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
	if ran[0] != "first" || ran[1] != "second" {
		t.Fatalf("order %v", ran)
	}
}

func TestSubmitTreeBeforeRun(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{})
	q, err := New(dir, func(job *Job, src string, _ func(string)) error {
		if _, err := os.Stat(filepath.Join(src, "PKGBUILD")); err != nil {
			t.Errorf("tree missing at start: %v", err)
		}
		close(started)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "PKGBUILD"), []byte("pkgname=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := archive.Pack(src, &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitTree(KindMakepkg, "pkg", 1, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
}

func TestReleaseKeepsPackageDropsTree(t *testing.T) {
	root := t.TempDir()
	q, err := New(root, func(job *Job, src string, _ func(string)) error {
		if err := os.MkdirAll(filepath.Join(src, "src"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(src, "src", "big.o"), []byte("obj"), 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(src, "demo.pkg.tar.zst"), []byte("pkg"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	job := q.SubmitAur("demo")
	waitStatus(t, q, job.ID, StatusSucceeded)
	if _, err := os.Stat(q.SrcDir(job.ID)); !os.IsNotExist(err) {
		t.Fatalf("build tree still present: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, job.ID, "artifacts", "demo.pkg.tar.zst"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "pkg" {
		t.Fatalf("package %q", got)
	}
}

func TestPruneKeepsQueuedTree(t *testing.T) {
	root := t.TempDir()
	q, err := New(root, func(job *Job, _ string, _ func(string)) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	q.mu.Lock()
	q.jobs["queued"] = &Job{ID: "queued", Status: StatusQueued}
	q.mu.Unlock()
	src := filepath.Join(root, "queued", "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "file.c"), []byte("int x;"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	for i := 0; i < keepFinished+2; i++ {
		name := filepath.Join(root, fmt.Sprintf("old-%d", i))
		if err := os.MkdirAll(name, 0o755); err != nil {
			t.Fatal(err)
		}
		when := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(name, when, when); err != nil {
			t.Fatal(err)
		}
	}
	q.pruneFinished()
	if _, err := os.Stat(filepath.Join(src, "file.c")); err != nil {
		t.Fatal(err)
	}
	left := 0
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if len(e.Name()) > 4 && e.Name()[:4] == "old-" {
			left++
		}
	}
	if left != keepFinished {
		t.Fatalf("kept %d old jobs", left)
	}
}

func TestStagePullThenDropSrc(t *testing.T) {
	root := t.TempDir()
	q, err := New(root, func(job *Job, _ string, _ func(string)) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	id := "9"
	src := q.SrcDir(id)
	if err := os.MkdirAll(filepath.Join(src, "out", "boot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "out", "boot", "vmlinuz"), []byte("kern"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "junk.o"), []byte("obj"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := &Job{ID: id, Pull: []string{"out"}}
	if err := q.stagePull(job); err != nil {
		t.Fatal(err)
	}
	if err := q.releaseWork(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src still present: %v", err)
	}
	f, err := os.Open(filepath.Join(q.artifactDir(id), PullArtifact))
	if err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := archive.Unpack(f, dest); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	got, err := os.ReadFile(filepath.Join(dest, "out", "boot", "vmlinuz"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "kern" {
		t.Fatalf("payload %q", got)
	}
}

func TestRejectEscapingPull(t *testing.T) {
	root := t.TempDir()
	q, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitStrategy("x", 1, []string{"true"}, []string{"../etc"}, []byte{}); err == nil {
		t.Fatal("expected bad pull path")
	}
}

func TestCPUCount(t *testing.T) {
	if got := CPUCount(16, "14"); got != 14 {
		t.Fatalf("cap %d", got)
	}
	if got := CPUCount(16, ""); got != 16 {
		t.Fatalf("empty %d", got)
	}
	if got := CPUCount(16, "32"); got != 16 {
		t.Fatalf("too high %d", got)
	}
	if got := CPUCount(8, "14"); got != 8 {
		t.Fatalf("above machine %d", got)
	}
	if got := CPUCount(16, "nope"); got != 16 {
		t.Fatalf("bad %d", got)
	}
}

func TestParallelWhenTheyFit(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	defer close(release)
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		started <- job.Name
		<-release
		return nil
	}, 4)
	if err != nil {
		t.Fatal(err)
	}
	q.push(q.newJob(KindMake, "a", 2))
	q.push(q.newJob(KindMake, "b", 2))
	got := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for len(got) < 2 {
		select {
		case name := <-started:
			got[name] = true
		case <-deadline:
			t.Fatalf("started %v", got)
		}
	}
}

func TestDoesNotSkipAJobThatDoesNotFit(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	defer close(release)
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		started <- job.Name
		<-release
		return nil
	}, 4)
	if err != nil {
		t.Fatal(err)
	}
	q.push(q.newJob(KindMake, "big", 4))
	q.push(q.newJob(KindMake, "small", 1))
	select {
	case name := <-started:
		if name != "big" {
			t.Fatalf("started %s", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("big never started")
	}
	select {
	case name := <-started:
		t.Fatalf("started %s while big holds the cores", name)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAurDoesNotOverlap(t *testing.T) {
	var mu sync.Mutex
	var n, max int
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		if job.dropPrep != nil {
			job.dropPrep()
		}
		if job.Jobs != 1 {
			t.Errorf("%s reserved %d cores", job.Name, job.Jobs)
		}
		mu.Lock()
		n++
		if n > max {
			max = n
		}
		mu.Unlock()
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		n--
		mu.Unlock()
		return nil
	}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitAurBatch([]AurBuild{{Name: "a"}, {Name: "b"}}); err != nil {
		t.Fatal(err)
	}
	waitSettled(t, q, 2)
	if max < 2 {
		t.Fatalf("serial packages did not overlap (max %d)", max)
	}
}

func TestSubmitAurTakesTheMachine(t *testing.T) {
	var mu sync.Mutex
	var n int
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		mu.Lock()
		n++
		if n > 1 {
			t.Errorf("overlap on %s", job.Name)
		}
		mu.Unlock()
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		n--
		mu.Unlock()
		return nil
	}, 8)
	if err != nil {
		t.Fatal(err)
	}
	q.SubmitAur("a")
	q.SubmitAur("b")
	waitSettled(t, q, 2)
}

func TestParallelPackagesSplitCores(t *testing.T) {
	got := make(chan int, 4)
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		if job.dropPrep != nil {
			job.dropPrep()
		}
		got <- job.Jobs
		return nil
	}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitAurBatch([]AurBuild{{Name: "a", Parallel: true}, {Name: "b", Parallel: true}}); err != nil {
		t.Fatal(err)
	}
	shares := map[int]int{}
	deadline := time.After(2 * time.Second)
	for len(shares) < 2 && shares[4] < 2 {
		select {
		case n := <-got:
			shares[n]++
		case <-deadline:
			t.Fatalf("shares %v", shares)
		}
	}
	if shares[4] != 2 {
		t.Fatalf("shares %v", shares)
	}
}

func TestLoneParallelTakesEveryCore(t *testing.T) {
	got := make(chan int, 1)
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		if job.dropPrep != nil {
			job.dropPrep()
		}
		got <- job.Jobs
		return nil
	}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitAurBatch([]AurBuild{{Name: "only", Parallel: true}}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != 8 {
			t.Fatalf("jobs %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout")
	}
}

func TestPrepBlocksOtherWork(t *testing.T) {
	started := make(chan string, 4)
	release := make(chan struct{})
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		if packageKind(job.Kind) {
			started <- job.Name
			<-release
			if job.dropPrep != nil {
				job.dropPrep()
			}
		}
		started <- "run:" + job.Name
		if packageKind(job.Kind) {
			<-release
		}
		return nil
	}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitAurBatch([]AurBuild{{Name: "pkg"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-started:
		if name != "pkg" {
			t.Fatalf("started %s", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("package never started")
	}
	for _, job := range q.List() {
		if job.Name == "pkg" && job.Jobs != 1 {
			t.Fatalf("serial reserved %d", job.Jobs)
		}
	}
	q.push(q.newJob(KindMake, "side", 1))
	select {
	case name := <-started:
		t.Fatalf("started %s during prep", name)
	case <-time.After(200 * time.Millisecond):
	}
	release <- struct{}{}
	got := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for !got["run:pkg"] || !got["run:side"] {
		select {
		case name := <-started:
			got[name] = true
		case <-deadline:
			t.Fatalf("started %v", got)
		}
	}
	release <- struct{}{}
	waitSettled(t, q, 2)
}

func TestCommandsDoNotOverlap(t *testing.T) {
	var mu sync.Mutex
	var n int
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		mu.Lock()
		n++
		if n > 1 {
			t.Errorf("overlap on %s", job.Name)
		}
		mu.Unlock()
		time.Sleep(40 * time.Millisecond)
		mu.Lock()
		n--
		mu.Unlock()
		return nil
	}, 8)
	if err != nil {
		t.Fatal(err)
	}
	q.push(q.newJob(KindCommand, "a", 1))
	q.push(q.newJob(KindCommand, "b", 1))
	waitSettled(t, q, 2)
}

func TestPackageCompileCap(t *testing.T) {
	var mu sync.Mutex
	var n, max, entered int
	release := make(chan struct{})
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		if job.dropPrep != nil {
			job.dropPrep()
		}
		mu.Lock()
		n++
		entered++
		if n > max {
			max = n
		}
		mu.Unlock()
		<-release
		mu.Lock()
		n--
		mu.Unlock()
		return nil
	}, 16)
	if err != nil {
		t.Fatal(err)
	}
	var pkgs []AurBuild
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		pkgs = append(pkgs, AurBuild{Name: name})
	}
	if _, err := q.SubmitAurBatch(pkgs); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		got := entered
		mu.Unlock()
		if got >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("entered %d", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	if entered != 4 || max != 4 {
		t.Fatalf("entered %d max %d", entered, max)
	}
	mu.Unlock()
	close(release)
	waitSettled(t, q, 5)
}

func waitSettled(t *testing.T, q *Queue, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		done := 0
		for _, job := range q.List() {
			if job.Status == StatusSucceeded || job.Status == StatusFailed {
				done++
			}
		}
		if done >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestSameSourceReusesJob(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	q, err := newQueue(t.TempDir(), func(job *Job, src string, _ func(string)) error {
		if runs.Add(1) == 1 {
			if err := os.WriteFile(filepath.Join(src, "marker"), []byte("kept"), 0o644); err != nil {
				t.Errorf("marker: %v", err)
			}
			close(started)
			<-release
		}
		return nil
	}, 4)
	if err != nil {
		t.Fatal(err)
	}
	blob := packFile(t, "file.c", "int x;\n")
	first, err := q.SubmitStrategy("zen", 1, []string{"make"}, []string{"file.c"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
	again := packFile(t, "file.c", "int x;\n")
	second, err := q.SubmitStrategy("zen", 2, []string{"make"}, []string{"file.c"}, again)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || !second.Reused {
		t.Fatalf("second job = %+v, want reused %s", second, first.ID)
	}
	stored, ok := q.Get(first.ID)
	if !ok || stored.Reused {
		t.Fatalf("stored job leaked reused: ok=%v %+v", ok, stored)
	}
	marker, err := os.ReadFile(filepath.Join(q.SrcDir(first.ID), "marker"))
	if err != nil || string(marker) != "kept" {
		t.Fatalf("source marker = %q, err %v", marker, err)
	}
	if got := len(q.List()); got != 1 {
		t.Fatalf("queued %d jobs", got)
	}
	changed := packFile(t, "file.c", "int y;\n")
	other, err := q.SubmitStrategy("zen", 1, []string{"make"}, []string{"file.c"}, changed)
	if err != nil {
		t.Fatal(err)
	}
	if other.ID == first.ID || other.Reused {
		t.Fatalf("changed tree reused %+v", other)
	}
	cmds, err := q.SubmitStrategy("zen", 1, []string{"make olddefconfig"}, []string{"file.c"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	if cmds.ID == first.ID || cmds.Reused {
		t.Fatalf("different commands reused %+v", cmds)
	}
	close(release)
	waitStatus(t, q, first.ID, StatusSucceeded)
	waitStatus(t, q, other.ID, StatusSucceeded)
	waitStatus(t, q, cmds.ID, StatusSucceeded)
	before := runs.Load()
	done, err := q.SubmitStrategy("zen", 1, []string{"make"}, []string{"file.c"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	if done.ID != first.ID || !done.Reused {
		t.Fatalf("finished job was not reused: %+v", done)
	}
	if runs.Load() != before {
		t.Fatalf("reused finished job ran again: %d -> %d", before, runs.Load())
	}
}

func TestFailedSourceCanRunAgain(t *testing.T) {
	var runs atomic.Int32
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		runs.Add(1)
		return fmt.Errorf("boom")
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	blob := packFile(t, "file.c", "int x;\n")
	first, err := q.SubmitStrategy("zen", 1, []string{"make"}, nil, blob)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, q, first.ID, StatusFailed)
	second, err := q.SubmitStrategy("zen", 1, []string{"make"}, nil, blob)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID || second.Reused {
		t.Fatalf("failed job was reused: %+v", second)
	}
	waitStatus(t, q, second.ID, StatusFailed)
	if runs.Load() != 2 {
		t.Fatalf("runs %d", runs.Load())
	}
}

func TestSameAurPackageIsNotQueuedTwice(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		once.Do(func() { close(started) })
		<-release
		return nil
	}, 4)
	if err != nil {
		t.Fatal(err)
	}
	first := q.SubmitAur("demo")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
	second := q.SubmitAur("demo")
	if second.ID != first.ID || !second.Reused {
		t.Fatalf("second aur = %+v", second)
	}
	close(release)
	waitStatus(t, q, first.ID, StatusSucceeded)
	third := q.SubmitAur("demo")
	if third.ID == first.ID || third.Reused {
		t.Fatalf("finished aur package was reused: %+v", third)
	}
}

func packFile(t *testing.T, name, body string) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := archive.Pack(dir, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func waitStatus(t *testing.T, q *Queue, id, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		job, ok := q.Get(id)
		if ok && job.Status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s status timeout, last ok=%v", id, ok)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestCommandEchoAndOutputs(t *testing.T) {
	root := t.TempDir()
	q, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	blob := packFile(t, "a.txt", "a")
	job, err := q.SubmitCommand("demo", 1, []string{"/bin/sh", "-c", "echo hi; mkdir -p target/release && printf x > target/release/demo && chmod +x target/release/demo"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, q, job.ID, StatusSucceeded)
	log, err := os.ReadFile(q.LogPath(job.ID))
	if err != nil || !strings.Contains(string(log), "hi") {
		t.Fatalf("log %q err %v", log, err)
	}
	if _, err := os.Stat(q.SrcDir(job.ID)); !os.IsNotExist(err) {
		t.Fatal("build tree was kept")
	}
	art := filepath.Join(q.artifactDir(job.ID), CommandArtifact)
	if _, err := os.Stat(art); err != nil {
		t.Fatal(err)
	}
}

func TestCommandReusesSameArgv(t *testing.T) {
	q, err := newQueue(t.TempDir(), func(job *Job, _ string, _ func(string)) error {
		return nil
	}, 2)
	if err != nil {
		t.Fatal(err)
	}
	blob := packFile(t, "a.txt", "a")
	first, err := q.SubmitCommand("demo", 1, []string{"cargo", "build"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, q, first.ID, StatusSucceeded)
	second, err := q.SubmitCommand("demo", 1, []string{"cargo", "build"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || !second.Reused {
		t.Fatalf("same command was not reused: %+v", second)
	}
	other, err := q.SubmitCommand("demo", 1, []string{"cargo", "test"}, blob)
	if err != nil {
		t.Fatal(err)
	}
	if other.Reused || other.ID == first.ID {
		t.Fatalf("different command reused %+v", other)
	}
	if _, err := q.SubmitCommand("demo", 1, nil, blob); err == nil {
		t.Fatal("empty command was accepted")
	}
}

func TestCopyChangedBins(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "old"), []byte("a"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := snapBins(src)
	if err := os.WriteFile(filepath.Join(src, "new"), []byte("b"), 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "co-bin")
	if err := copyChangedBins(dest, before, src); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "new")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "old")); !os.IsNotExist(err) {
		t.Fatal("old binary was copied")
	}
}

func TestBuiltEnoughKeepsPackage(t *testing.T) {
	if err := builtEnough(fmt.Errorf("exit status 1"), []string{"flutter.pkg.tar.zst"}); err != nil {
		t.Fatal(err)
	}
	if err := builtEnough(fmt.Errorf("exit status 12"), nil); err == nil {
		t.Fatal("expected the build error")
	}
	if err := builtEnough(nil, nil); err == nil {
		t.Fatal("expected no packages")
	}
}
