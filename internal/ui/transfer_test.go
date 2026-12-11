package ui

import (
	"strings"
	"testing"
	"time"
)

func TestTransferShowsPhaseBarAndETA(t *testing.T) {
	Enabled = false
	got := Transfer(TransferView{
		Label:    "pull target",
		Phase:    "copying",
		Pct:      22,
		Done:     4_509_715_661, // 4.2 GiB
		Total:    19 * 1024 * 1024 * 1024,
		Rate:     86 * 1024 * 1024,
		ETA:      3*time.Minute + 36*time.Second,
		ETAKnown: true,
	})
	for _, want := range []string{"pull target", "copying", "22%", "4.2 GB / 19 GB", "86 MB/s", "eta 3m 36s", "#"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != 3 {
		t.Fatalf("lines:\n%s", got)
	}
}

func TestTransferCheckCountsFiles(t *testing.T) {
	Enabled = false
	got := Transfer(TransferView{
		Label:      "pull cargo registry",
		Phase:      "checking",
		Pct:        51,
		FilesDone:  7040,
		FilesTotal: 13800,
	})
	if !strings.Contains(got, "7,040 / 13,800 files") {
		t.Fatalf("%s", got)
	}
}

func TestTransferScanSlides(t *testing.T) {
	Enabled = false
	got := Transfer(TransferView{Label: "pull cargo git", Phase: "scanning", Pct: -1, Frame: 0})
	if !strings.Contains(got, "[######") || !strings.Contains(got, "scanning files") {
		t.Fatalf("%s", got)
	}
	if strings.Contains(got, "%") {
		t.Fatalf("scan should not invent a percent\n%s", got)
	}
}

func TestTransferDoneFitsTheSummary(t *testing.T) {
	Enabled = true
	got := TransferDone("pull cargo registry", "1.6 MB in 4s")
	if !strings.Contains(got, "✔") || !strings.Contains(got, "pull cargo registry") || !strings.Contains(got, "1.6 MB in 4s") {
		t.Fatalf("%s", got)
	}
}

func TestFormatBytes(t *testing.T) {
	if got := FormatBytes(980); got != "980 B" {
		t.Fatalf("%s", got)
	}
	if got := FormatBytes(1677721); got != "1.6 MB" {
		t.Fatalf("%s", got)
	}
	if got := FormatRate(86 * 1024 * 1024); got != "86 MB/s" {
		t.Fatalf("%s", got)
	}
}
