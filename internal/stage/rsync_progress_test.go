package stage

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chris-Alexander-Pop/co/internal/ui"
)

func TestParseProgress(t *testing.T) {
	line := "      8,388,608B  66%    205KB/s    0:00:40 (xfr#1, to-chk=2/4)"
	p, ok := parseProgress(line)
	if !ok {
		t.Fatal("did not parse")
	}
	if p.Bytes != 8388608 || p.Pct != 66 || p.Rate != 205*1024 || p.Time != 40*time.Second {
		t.Fatalf("%+v", p)
	}
	if !p.HasCheck || p.Check != "to-chk" || p.Xfr != 1 || p.Remain != 2 || p.Total != 4 {
		t.Fatalf("%+v", p)
	}
	early, ok := parseProgress("         32,768B   0%       0B/s    0:00:00  ")
	if !ok || early.HasCheck || early.Bytes != 32768 || early.Pct != 0 {
		t.Fatalf("%+v %v", early, ok)
	}
	fast, ok := parseProgress("     12,582,912B 100%   1.57GB/s    0:00:00 (xfr#2, to-chk=0/4)")
	if !ok || fast.Pct != 100 || fast.Bytes != 12582912 {
		t.Fatalf("%+v %v", fast, ok)
	}
	scan, ok := parseProgress("  1,234B   0%    1.5MB/s    0:01:02 (xfr#3, ir-chk=10/100)")
	if !ok || scan.Check != "ir-chk" || scan.Remain != 10 || scan.Total != 100 {
		t.Fatalf("%+v %v", scan, ok)
	}
	if _, ok := parseProgress("sent 10 bytes  received 20 bytes"); ok {
		t.Fatal("stats line parsed as progress")
	}
}

func TestDescribeUsesFileCheckWhenBytesStayAtZero(t *testing.T) {
	p, ok := parseProgress("              0B   0%       0B/s    0:00:00 (xfr#0, to-chk=1/4)")
	if !ok {
		t.Fatal("parse")
	}
	v := describe(p, 2*time.Second)
	if v.Phase != "checking" || v.Pct != 75 || v.FilesDone != 3 || v.FilesTotal != 4 {
		t.Fatalf("%+v", v)
	}
}

func TestDescribeUsesBytePercentWhileCopying(t *testing.T) {
	p, ok := parseProgress("      8,388,608B  66%    205KB/s    0:00:40 (xfr#1, to-chk=2/4)")
	if !ok {
		t.Fatal("parse")
	}
	v := describe(p, 20*time.Second)
	if v.Phase != "copying" || v.Pct != 66 || !v.ETAKnown || v.ETA != 40*time.Second {
		t.Fatalf("%+v", v)
	}
	if v.Total <= v.Done {
		t.Fatalf("total %+v", v)
	}
}

func TestDescribeScanIsIndeterminate(t *testing.T) {
	p, ok := parseProgress("  1,234B   0%    0B/s    0:00:00 (xfr#0, ir-chk=10/100)")
	if !ok {
		t.Fatal("parse")
	}
	v := describe(p, time.Second)
	if v.Phase != "scanning" || v.Pct != -1 || v.FilesTotal != 100 {
		t.Fatalf("%+v", v)
	}
}

func TestReadProgressKeepsTheLastUpdate(t *testing.T) {
	raw := "\r         32,768B   0%       0B/s    0:00:00  \r      8,388,608B  66%    205KB/s    0:00:40 (xfr#1, to-chk=2/4)\n"
	var last Progress
	var n int
	readProgress(strings.NewReader(raw), func(p Progress) {
		last = p
		n++
	})
	if n != 2 || last.Pct != 66 || last.Remain != 2 {
		t.Fatalf("n=%d %+v", n, last)
	}
}

func TestFinishSummary(t *testing.T) {
	if got := finishSummary(0, 3*time.Second); got != "up to date" {
		t.Fatalf("%s", got)
	}
	if got := finishSummary(256*1024, 200*time.Millisecond); got != "256 KB" {
		t.Fatalf("%s", got)
	}
	if got := finishSummary(1677721, 4*time.Second); got != "1.6 MB in 4s" {
		t.Fatalf("%s", got)
	}
}

func TestLocalRsyncEndsWithASummary(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	body := bytes.Repeat([]byte("x"), 256*1024)
	if err := os.WriteFile(filepath.Join(src, "a.bin"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	prev, prevOn := ui.Out, ui.Enabled
	var buf bytes.Buffer
	ui.Out = &buf
	ui.Enabled = false
	t.Cleanup(func() {
		ui.Out = prev
		ui.Enabled = prevOn
	})

	run := func() string {
		buf.Reset()
		live := startLive("pull sample")
		argv := []string{"-a", "--partial", "--info=progress2,name0,stats0", "--outbuf=N", src + "/", dst + "/"}
		var errb bytes.Buffer
		if err := drive(argv, live, &errb); err != nil {
			live.abort()
			t.Fatalf("rsync: %v %s", err, errb.String())
		}
		live.success()
		return buf.String()
	}
	if got := run(); !strings.Contains(got, "pull sample") || !strings.Contains(got, "256 KB") {
		t.Fatalf("first summary:\n%s", got)
	}
	if got := run(); !strings.Contains(got, "up to date") {
		t.Fatalf("second summary:\n%s", got)
	}
	if strings.Contains(buf.String(), "sent ") || strings.Contains(buf.String(), "speedup") {
		t.Fatalf("raw stats leaked:\n%s", buf.String())
	}
}
