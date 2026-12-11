package stage

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chris-Alexander-Pop/co/internal/ui"
)

// progressRE matches one rsync --info=progress2 line. The time field counts
// down while bytes are moving, then becomes the elapsed time at 100%.
var progressRE = regexp.MustCompile(`(?i)^\s*([\d,]+(?:\.\d+)?)([KMGT]?B)?\s+(\d+)%\s+([\d,]+(?:\.\d+)?)([KMGT]?B)/s\s+(\d+):(\d{2}):(\d{2})(?:\s+\(xfr#(\d+),\s*(to-chk|ir-chk)=(\d+)/(\d+)\))?\s*$`)

// Progress is one parsed progress2 update.
type Progress struct {
	Bytes    int64
	Pct      int
	Rate     float64
	Time     time.Duration
	Xfr      int
	Check    string
	Remain   int
	Total    int
	HasCheck bool
}

func parseProgress(line string) (Progress, bool) {
	m := progressRE.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return Progress{}, false
	}
	bytesN, ok := parseSize(m[1], m[2])
	if !ok {
		return Progress{}, false
	}
	pct, err := strconv.Atoi(m[3])
	if err != nil {
		return Progress{}, false
	}
	rate, ok := parseSize(m[4], m[5])
	if !ok {
		return Progress{}, false
	}
	hours, _ := strconv.Atoi(m[6])
	mins, _ := strconv.Atoi(m[7])
	secs, _ := strconv.Atoi(m[8])
	p := Progress{
		Bytes: bytesN,
		Pct:   pct,
		Rate:  float64(rate),
		Time:  time.Duration(hours)*time.Hour + time.Duration(mins)*time.Minute + time.Duration(secs)*time.Second,
	}
	if m[10] != "" {
		p.HasCheck = true
		p.Check = strings.ToLower(m[10])
		p.Xfr, _ = strconv.Atoi(m[9])
		p.Remain, _ = strconv.Atoi(m[11])
		p.Total, _ = strconv.Atoi(m[12])
	}
	return p, true
}

func parseSize(num, unit string) (int64, bool) {
	f, err := strconv.ParseFloat(strings.ReplaceAll(num, ",", ""), 64)
	if err != nil {
		return 0, false
	}
	mul, ok := unitMul(unit)
	if !ok {
		return 0, false
	}
	return int64(f*mul + 0.5), true
}

func unitMul(unit string) (float64, bool) {
	switch strings.ToUpper(unit) {
	case "", "B":
		return 1, true
	case "KB":
		return 1024, true
	case "MB":
		return 1024 * 1024, true
	case "GB":
		return 1024 * 1024 * 1024, true
	case "TB":
		return 1024 * 1024 * 1024 * 1024, true
	default:
		return 0, false
	}
}

// describe picks the meter. A cache that is already on disk stays at 0% of
// bytes while rsync walks the tree, so that walk is the bar. A real copy uses
// the byte percent, the rate, and rsync's own remaining time.
func describe(p Progress, elapsed time.Duration) ui.TransferView {
	v := ui.TransferView{
		Elapsed: elapsed,
		Done:    p.Bytes,
		Rate:    p.Rate,
	}
	if p.HasCheck {
		v.FilesTotal = p.Total
		if p.Check == "to-chk" && p.Total >= p.Remain {
			v.FilesDone = p.Total - p.Remain
		}
	}
	switch {
	case p.Check == "ir-chk":
		v.Phase = "scanning"
		v.Pct = -1
	case p.Pct >= 1 && p.Rate > 0:
		v.Phase = "copying"
		fillCopy(&v, p)
	case p.Check == "to-chk" && p.Total > 0:
		v.Phase = "checking"
		v.Pct = v.FilesDone * 100 / p.Total
		if v.FilesDone > 0 && p.Remain > 0 && elapsed >= time.Second {
			eta := elapsed.Seconds() * float64(p.Remain) / float64(v.FilesDone)
			if eta >= 1 {
				v.ETA = time.Duration(eta * float64(time.Second))
				v.ETAKnown = true
			}
		}
	case p.Rate > 0 && p.Bytes > 0:
		v.Phase = "copying"
		fillCopy(&v, p)
	default:
		v.Phase = "scanning"
		v.Pct = -1
	}
	return v
}

func fillCopy(v *ui.TransferView, p Progress) {
	v.Pct = p.Pct
	if v.Pct > 100 {
		v.Pct = 100
	}
	if v.Pct < 0 {
		v.Pct = 0
	}
	if p.Pct > 0 && p.Pct < 100 {
		v.Total = p.Bytes * 100 / int64(p.Pct)
	} else if p.Pct >= 100 {
		v.Total = p.Bytes
	}
	if p.Pct < 100 && p.Rate > 0 && p.Time >= time.Second {
		v.ETA = p.Time
		v.ETAKnown = true
	}
}

func finishSummary(n int64, elapsed time.Duration) string {
	if n < 64*1024 {
		return "up to date"
	}
	size := ui.FormatBytes(n)
	if elapsed < time.Second {
		return size
	}
	return size + " in " + ui.FormatElapsed(elapsed)
}

func readProgress(r io.Reader, fn func(Progress)) {
	br := bufio.NewReaderSize(r, 64*1024)
	var buf []byte
	flush := func() {
		if len(buf) == 0 {
			return
		}
		if p, ok := parseProgress(string(buf)); ok {
			fn(p)
		}
		buf = buf[:0]
	}
	for {
		b, err := br.ReadByte()
		if err != nil {
			flush()
			return
		}
		if b == '\r' || b == '\n' {
			flush()
			continue
		}
		buf = append(buf, b)
		if len(buf) > 4096 {
			buf = buf[:0]
		}
	}
}

// live redraws one transfer. Call success or abort exactly once.
type live struct {
	label   string
	started time.Time
	stopCh  chan struct{}
	wg      sync.WaitGroup

	mu   sync.Mutex
	prog Progress
	have bool
	max  int64
	note string

	stopOnce   sync.Once
	finishOnce sync.Once
	frame      int
	lines      int
	last       string
	lastPct    int
	logged     time.Time
}

func startLive(label string) *live {
	l := &live{
		label:   label,
		started: time.Now(),
		stopCh:  make(chan struct{}),
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		// A sync that is already up to date should not flash a meter.
		timer := time.NewTimer(150 * time.Millisecond)
		select {
		case <-l.stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
		l.paint()
		interval := 100 * time.Millisecond
		if !ui.Enabled {
			interval = time.Second
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-l.stopCh:
				return
			case <-t.C:
				l.paint()
			}
		}
	}()
	return l
}

func (l *live) stop() {
	l.stopOnce.Do(func() {
		close(l.stopCh)
		l.wg.Wait()
	})
}

func (l *live) set(p Progress) {
	l.mu.Lock()
	l.prog = p
	l.have = true
	if p.Bytes > l.max {
		l.max = p.Bytes
	}
	l.mu.Unlock()
}

func (l *live) setNote(note string) {
	l.mu.Lock()
	l.note = note
	l.mu.Unlock()
}

func (l *live) snapshot() ui.TransferView {
	l.mu.Lock()
	defer l.mu.Unlock()
	var v ui.TransferView
	if l.have {
		v = describe(l.prog, time.Since(l.started))
	} else {
		v.Phase = "starting"
		v.Pct = -1
		v.Elapsed = time.Since(l.started)
	}
	v.Label = l.label
	v.Note = l.note
	v.Frame = l.frame
	l.frame++
	return v
}

func (l *live) paint() {
	view := l.snapshot()
	if ui.Enabled {
		block := ui.Transfer(view)
		if block == l.last {
			return
		}
		l.last = block
		l.lines = ui.Paint(ui.Out, l.lines, block)
		return
	}
	if view.Phase == "starting" && view.Elapsed < time.Second {
		return
	}
	line := ui.TransferPlain(view)
	if line == l.last {
		return
	}
	if !l.logged.IsZero() && view.Pct == l.lastPct && time.Since(l.logged) < 5*time.Second {
		return
	}
	l.last = line
	l.lastPct = view.Pct
	l.logged = time.Now()
	fmt.Fprintln(ui.Out, "  "+line)
}

func (l *live) success() {
	l.stop()
	l.finishOnce.Do(func() {
		l.mu.Lock()
		n := l.max
		elapsed := time.Since(l.started)
		label := l.label
		lines := l.lines
		l.mu.Unlock()
		text := ui.TransferDone(label, finishSummary(n, elapsed))
		if ui.Enabled {
			ui.Paint(ui.Out, lines, text)
			return
		}
		fmt.Fprint(ui.Out, text)
	})
}

func (l *live) abort() {
	l.stop()
	l.finishOnce.Do(func() {
		ui.Clear(ui.Out, l.lines)
		l.lines = 0
	})
}

// drive runs one rsync and folds its progress2 stream into live.
// The raw stats block never reaches the terminal.
func drive(argv []string, live *live, errb *bytes.Buffer) error {
	if errb == nil {
		errb = &bytes.Buffer{}
	}
	cmd := exec.Command("rsync", argv...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = errb
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		readProgress(stdout, live.set)
	}()
	waitErr := cmd.Wait()
	<-done
	return waitErr
}

func clipErr(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
