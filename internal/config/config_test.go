package config

import "testing"

func TestCacheModeDefaults(t *testing.T) {
	c := &Config{URL: "http://builder", Token: "t", PkgMode: "compile"}
	if err := c.normalize(); err != nil {
		t.Fatal(err)
	}
	if c.Mode != "cloud" || c.Check != "cloud" || c.SSH != "deploy" || c.Container != "deploy-co-1" {
		t.Fatalf("%+v", c)
	}
	c.Mode = "sideways"
	if err := c.normalize(); err == nil {
		t.Fatal("bad mode was accepted")
	}
}
