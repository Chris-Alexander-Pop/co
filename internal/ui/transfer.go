package ui

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// TransferView is one cache sync, redrawn in place while it runs.
type TransferView struct {
	Label      string
	Phase      string // starting, scanning, checking, copying
	Pct        int    // negative means the total is not known yet
	Frame      int
	Done       int64
	Total      int64
	Rate       float64
	FilesDone  int
	FilesTotal int
	Elapsed    time.Duration
	ETA        time.Duration
	ETAKnown   bool
	Note       string
}

// Transfer is the live block: a title, a meter, and one line of figures.
func Transfer(v TransferView) string {
	var b strings.Builder
	mark := "->"
	phase := phaseLabel(v.Phase)
	if Enabled {
		mark = wrap(brand, "→")
		if phase != "" {
			phase = "    " + wrap(cAmber, phase)
		}
	} else if phase != "" {
		phase = "    " + phase
	}
	fmt.Fprintf(&b, "  %s %s%s\n", mark, v.Label, phase)
	if v.Pct < 0 {
		fmt.Fprintf(&b, "  %s\n", Indeterminate(v.Frame))
	} else {
		fmt.Fprintf(&b, "  %s\n", Bar(v.Pct))
	}
	if detail := transferDetail(v); detail != "" {
		fmt.Fprintf(&b, "  %s\n", Dim(detail))
	}
	if v.Note != "" {
		fmt.Fprintf(&b, "  %s\n", Dim(v.Note))
	}
	return b.String()
}

// TransferPlain is the same status on one line, for a log that cannot redraw.
func TransferPlain(v TransferView) string {
	phase := v.Phase
	if phase == "" || phase == "starting" {
		phase = "connecting"
	}
	pct := ""
	if v.Pct >= 0 {
		pct = fmt.Sprintf(" %d%%", v.Pct)
	}
	return fmt.Sprintf("%s  %s%s  %s", v.Label, phase, pct, transferDetail(v))
}

// TransferDone replaces the live block once the sync has finished.
func TransferDone(label, summary string) string {
	mark := "OK"
	if Enabled {
		mark = wrap(green, "✔")
	}
	name := fit(label, 22)
	if summary == "" {
		return fmt.Sprintf("  %s %s\n", mark, strings.TrimRight(name, " "))
	}
	return fmt.Sprintf("  %s %s  %s\n", mark, name, Dim(summary))
}

// Clear removes a block that Paint left on screen.
func Clear(out io.Writer, lines int) {
	if !Enabled || lines <= 0 || out == nil {
		return
	}
	fmt.Fprintf(out, "\033[%dA\033[J", lines)
}

// Indeterminate is the meter used before the total size is known.
// The block slides so a long file listing still looks alive.
func Indeterminate(frame int) string {
	const width = 28
	const block = 6
	span := width - block
	pos := 0
	if span > 0 {
		cycle := span * 2
		p := frame % cycle
		if p < 0 {
			p += cycle
		}
		if p > span {
			p = cycle - p
		}
		pos = p
	}
	if !Enabled {
		var b strings.Builder
		b.WriteByte('[')
		for i := 0; i < width; i++ {
			if i >= pos && i < pos+block {
				b.WriteByte('#')
			} else {
				b.WriteByte('-')
			}
		}
		b.WriteByte(']')
		return b.String()
	}
	var b strings.Builder
	i := 0
	for i < width {
		fill := i >= pos && i < pos+block
		j := i + 1
		for j < width && (j >= pos && j < pos+block) == fill {
			j++
		}
		glyph := "░"
		code := cEmpty
		if fill {
			glyph = "█"
			code = cFill
		}
		b.WriteString(wrap(code, strings.Repeat(glyph, j-i)))
		i = j
	}
	return b.String()
}

func phaseLabel(phase string) string {
	switch phase {
	case "scanning", "checking", "copying":
		return phase
	default:
		return ""
	}
}

func transferDetail(v TransferView) string {
	var parts []string
	switch v.Phase {
	case "copying":
		switch {
		case v.Total > v.Done && v.Done > 0:
			parts = append(parts, FormatBytes(v.Done)+" / "+FormatBytes(v.Total))
		case v.Done > 0:
			parts = append(parts, FormatBytes(v.Done))
		}
		if v.Rate >= 1 {
			parts = append(parts, FormatRate(v.Rate))
		}
	case "checking":
		parts = append(parts, fmt.Sprintf("%s / %s files", commas(v.FilesDone), commas(v.FilesTotal)))
		if v.Done >= 64*1024 {
			parts = append(parts, FormatBytes(v.Done))
		}
	case "scanning":
		if v.FilesTotal > 0 {
			parts = append(parts, fmt.Sprintf("%s files", commas(v.FilesTotal)))
		} else {
			parts = append(parts, "scanning files")
		}
	default:
		parts = append(parts, "connecting")
	}
	if c := transferClock(v); c != "" {
		parts = append(parts, c)
	}
	return strings.Join(parts, "    ")
}

func transferClock(v TransferView) string {
	if v.ETAKnown && v.ETA >= time.Second {
		return "eta " + FormatElapsed(v.ETA)
	}
	if v.Elapsed >= time.Second {
		return FormatElapsed(v.Elapsed)
	}
	return ""
}

// FormatBytes renders a size the way the transfer line does: 980 B, 1.6 MB, 12 GB.
func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div := int64(unit)
	exp := 0
	for n/div >= unit && exp < 4 {
		div *= unit
		exp++
	}
	v := float64(n) / float64(div)
	suffix := []string{"KB", "MB", "GB", "TB", "PB"}[exp]
	if v >= 10 {
		return fmt.Sprintf("%.0f %s", v, suffix)
	}
	return fmt.Sprintf("%.1f %s", v, suffix)
}

// FormatRate renders bytes per second.
func FormatRate(bps float64) string {
	if bps < 0 {
		bps = 0
	}
	return FormatBytes(int64(bps)) + "/s"
}

func commas(n int) string {
	if n < 0 {
		return "-" + commas(-n)
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	lead := len(s) % 3
	if lead == 0 {
		lead = 3
	}
	var b strings.Builder
	b.WriteString(s[:lead])
	for i := lead; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
