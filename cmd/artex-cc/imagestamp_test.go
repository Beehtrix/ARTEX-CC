package main

import (
	"os"
	"regexp"
	"testing"
)

// docker-compose.yml warns about a stale image only when the stamp changes, so
// a release that leaves it behind would let the next upgrade's stale image
// start silently.
func TestImageStampIsLatestRelease(t *testing.T) {
	changelog, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	release := regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\]`).FindSubmatch(changelog)
	if release == nil {
		t.Fatal("no released version heading in CHANGELOG.md")
	}
	env, err := os.ReadFile("../../docker/image-stamp.env")
	if err != nil {
		t.Fatal(err)
	}
	stamp := regexp.MustCompile(`(?m)^ARTEX_IMAGE_STAMP=(.*)$`).FindSubmatch(env)
	if stamp == nil {
		t.Fatal("no ARTEX_IMAGE_STAMP line in docker/image-stamp.env")
	}
	if string(stamp[1]) != string(release[1]) {
		t.Errorf("docker/image-stamp.env has ARTEX_IMAGE_STAMP=%s, but the latest CHANGELOG release is %s; set it to %s", stamp[1], release[1], release[1])
	}
}
