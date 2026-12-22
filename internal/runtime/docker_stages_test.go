package runtime

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const manyStages = `# syntax=docker/dockerfile:1
ARG VERSION=20 IMAGE="node"
arg SUFFIX
FROM ${IMAGE}:${VERSION:-1}-alpine AS deps
ARG IMAGE=other
RUN npm ci && \
    # FROM comment
    echo done
RUN <<END
FROM heredoc
END
FROM --platform=$BUILDPLATFORM \
  golang:1 as build
FROM deps
FROM scratch
FROM --platform=linux/s390x debian:13
FROM base$UNKNOWN:
FROM nginx:1`

func TestFindStages(t *testing.T) {
	var bases []string
	stages := findStages(manyStages, map[string]string{"VERSION": "24"})
	for _, s := range stages {
		bases = append(bases, s.base)
	}
	if !slices.Equal(bases, []string{"node:24-alpine", "golang:1", "", "", "", "", "nginx:1"}) {
		t.Errorf("%q", bases)
	}
	marked := markStages(manyStages, stages, "pnl_1")
	const mark = "\nLABEL dev.gocker.stage=pnl_1"
	if strings.Count(marked, mark) != 7 || !strings.Contains(marked, "AS deps"+mark+"\nARG") || !strings.Contains(marked, "  golang:1 as build"+mark) || !strings.HasSuffix(marked, "FROM nginx:1"+mark) {
		t.Errorf("marked\n%s", marked)
	}
	if s := findStages("# escape=`\nRUN a `\nFROM x\nFROM y:1\r\n", nil); len(s) != 1 || s[0].base != "y:1" {
		t.Errorf("%+v", s)
	}
	if s := findStages("", nil); len(s) != 0 {
		t.Errorf("%+v", s)
	}
}

// Without this, a server builds on the base image of its first day for ever.
func TestBuildRefreshesBaseImages(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.images[appImage], f.buildReply, f.pullStream = ownImage(panelOf(t, d), "app_1"), `{"stream":"ok\n"}`, `{"status":"Pull complete"}`
	src := writeFiles(t, t.TempDir(), map[string]string{"Dockerfile": "FROM node:24 AS a\nRUN x\nFROM scratch\nCOPY --from=a /x /x\n"})
	r := core.BuildRequest{App: core.App{ID: "app_1", Slug: "blog", BuildMethod: core.BuildDockerfile}, DeploymentID: "dep_1", Number: 3, Dir: src}
	build := func(id, sum string) string {
		t.Helper()
		f.pullID, f.pullSum = "sha256:"+id, strings.Repeat(sum, 32)
		f.forget()
		if _, err := d.Build(bg, r, io.Discard); err != nil {
			t.Fatal(err)
		}
		if a, b := slices.Index(f.calls, "POST /images/create"), slices.Index(f.calls, "POST /build"); a < 0 || a > b {
			t.Errorf("did not look for a newer base image first: %q", f.calls)
		}
		return "node@sha256:" + f.pullSum
	}
	first := build("a", "aa")
	f.inUse = first // a version that is still kept was built on it
	second := build("b", "bb")
	if f.images[first] == nil || f.images[second] == nil {
		t.Error("an image is missing")
	}
	f.inUse = ""
	third := build("c", "cc")
	if f.images[first] != nil || f.images[second] != nil || f.images[third] == nil {
		t.Error("old base images fill the disk")
	}

	// What the first steps leave behind has no name; the label tells that it is ours.
	var dockerfile string
	for _, l := range listTar(t, bytes.NewReader(f.built)) {
		if text, ok := strings.CutPrefix(l, dockerfileName+"="); ok {
			dockerfile = text
		}
	}
	mark := labelStage + "=" + panelOf(t, d)
	if strings.Count(dockerfile, "LABEL "+mark) != 2 {
		t.Errorf("Dockerfile\n%s", dockerfile)
	}
	if q := f.queries["POST /images/prune"]; !strings.Contains(q, "dangling") || !strings.Contains(q, "dev.gocker.stage%3D"+panelOf(t, d)) || !strings.Contains(q, "until") {
		t.Errorf("cleaned up with %q", q)
	}

	// Without a connection the copy on this machine is good enough.
	f.pullStream = "unreachable"
	if _, err := d.Build(bg, r, io.Discard); err != nil {
		t.Error(err)
	}
}
