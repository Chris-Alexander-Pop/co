package main

import (
	"reflect"
	"testing"

	"github.com/Chris-Alexander-Pop/co/internal/aur"
)

func TestResolvePkgMode(t *testing.T) {
	got, err := resolvePkgMode("", "")
	if err != nil || got != modeCompile {
		t.Fatalf("default: %q %v", got, err)
	}
	got, err = resolvePkgMode("", modeCache)
	if err != nil || got != modeCache {
		t.Fatalf("config: %q %v", got, err)
	}
	got, err = resolvePkgMode("compilation-offload", modeLocal)
	if err != nil || got != modeCompile {
		t.Fatalf("flag wins: %q %v", got, err)
	}
	got, err = resolvePkgMode("cache-offload", modeCompile)
	if err != nil || got != modeCache {
		t.Fatalf("cache alias: %q %v", got, err)
	}
	if _, err := resolvePkgMode("cloud", modeLocal); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseAurFlags(t *testing.T) {
	opt, err := parseAurFlags([]string{"--mode", "compile", "--fallback", "cancel", "--ignore", "a,b", "pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if opt.Mode != "compile" || opt.Fallback != "cancel" || !reflect.DeepEqual(opt.Ignore, []string{"a", "b"}) || !reflect.DeepEqual(opt.Rest, []string{"pkg"}) {
		t.Fatalf("%+v", opt)
	}
	if _, err := parseAurFlags([]string{"--mode"}); err == nil {
		t.Fatal("expected error")
	}
	if _, err := parseAurFlags([]string{"--fallback", "cloud"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestClassifyInvocation(t *testing.T) {
	cases := []struct {
		tool string
		args []string
		kind string
		aur  bool
		name string
	}{
		{"yay", nil, "upgrade", false, "bare yay"},
		{"yay", []string{"-Syu"}, "upgrade", false, "full upgrade"},
		{"yay", []string{"-Sua", "--noconfirm"}, "upgrade", true, "aur only"},
		{"yay", []string{"--noconfirm"}, "upgrade", false, "noconfirm defaults to upgrade"},
		{"yay", []string{"-S", "neovim"}, "install", false, "named install"},
		{"yay", []string{"neovim"}, "install", false, "implicit install"},
		{"yay", []string{"--repo", "-Syu"}, "pass", false, "repo flag stays with yay"},
		{"yay", []string{"-Ss", "neovim"}, "pass", false, "search"},
		{"yay", []string{"-Rns", "neovim"}, "pass", false, "remove"},
		{"pacman", []string{"-Syu"}, "upgrade", false, "pacman upgrade"},
		{"pacman", []string{"-S", "neovim"}, "pass", false, "pacman install stays local"},
		{"pacman", []string{"-Q"}, "pass", false, "query"},
		{"pacman", nil, "pass", false, "pacman with no args"},
	}
	for _, tc := range cases {
		got := classifyInvocation(tc.tool, tc.args)
		if got.Kind != tc.kind || got.AurOnly != tc.aur {
			t.Fatalf("%s: got kind %s aur %v, want %s aur %v", tc.name, got.Kind, got.AurOnly, tc.kind, tc.aur)
		}
	}
	got := classifyInvocation("yay", []string{"-Syu", "--ignore", "hyprland,hyprlock"})
	if got.Kind != "upgrade" || !reflect.DeepEqual(got.Ignore, []string{"hyprland", "hyprlock"}) {
		t.Fatalf("ignore: %+v", got)
	}
}

func TestDropIgnored(t *testing.T) {
	in := []aur.Upgrade{{Name: "a", New: "2"}, {Name: "b", New: "3"}}
	got := dropIgnored(in, []string{"a"})
	if len(got) != 1 || got[0].Name != "b" {
		t.Fatalf("%+v", got)
	}
	if !reflect.DeepEqual(dropIgnoredNames([]string{"a", "b"}, []string{"b"}), []string{"a"}) {
		t.Fatal("names")
	}
}
