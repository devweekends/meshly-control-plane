package detect

import (
	"strings"
	"testing"
)

func warningOf(a *App, code string) *Finding {
	for i := range a.Warnings {
		if a.Warnings[i].Code == code {
			return &a.Warnings[i]
		}
	}
	return nil
}

// Our machines are x86: a repository that pins ARM is told so before it is
// built, and one that picks by machine is left alone.
func TestArmChoices(t *testing.T) {
	res := run(t, mapRepo{
		// FROM --platform=linux/arm64, and an ARM-only base in another stage.
		"pinned/Dockerfile": "FROM --platform=linux/arm64 golang:1.23 AS build\nRUN go build -o /app .\n" +
			"FROM arm64v8/alpine:3.20\nCOPY --from=build /app /app\nEXPOSE 8080\nCMD [\"/app\"]\n",
		// Docker Hub's other ARM images, written in full.
		"base/Dockerfile": "from docker.io/arm32v7/node:20-slim\nCMD [\"node\", \"i.js\"]\n",
		// A cross-build: the platform is a variable, the output is for the target.
		"cross/Dockerfile": "FROM --platform=$BUILDPLATFORM golang:1.23 AS build\nARG TARGETARCH\n" +
			"RUN curl -fsSL https://example.com/tool-linux-${TARGETARCH}.tar.gz | tar xz\nFROM alpine:3.20\n",
		// A download of an ARM-only program in the Dockerfile itself.
		"dl/Dockerfile": "FROM debian:12\nRUN curl -fsSLo /usr/local/bin/tool https://user:secret@releases.example.com/v1/tool-linux-aarch64?token=abc\n",
		// A script that downloads ARM only, and one that picks by machine.
		"api/package.json":              `{"scripts":{"start":"node index.js"},"dependencies":{"express":"4"}}`,
		"api/scripts/setup.sh":          "#!/bin/sh\nwget https://github.com/acme/cli/releases/download/v2/cli_linux_arm64.tar.gz\n",
		"api/install.sh":                "case \"$(uname -m)\" in\n aarch64) u=https://dl.example.com/x-arm64 ;;\n x86_64) u=https://dl.example.com/x-amd64 ;;\nesac\n",
		"api/node_modules/pkg/build.sh": "curl https://example.com/prebuilt-arm64.tgz",
		// Compose files are not run, but say how the owner builds.
		"docker-compose.yml": "services:\n  api:\n    build: ./api\n    platform: linux/arm64/v8\n",
		"web/compose.yaml":   "services:\n  web:\n    image: nginx\n    platform: \"linux/amd64\"\n",
		"web/index.html":     "<!doctype html>",
	})

	pinned := app(t, res, "pinned")
	if w := warningOf(pinned, "arm_platform"); w == nil || !strings.Contains(w.Message, "`FROM --platform=linux/arm64`") || w.File != "pinned/Dockerfile" {
		t.Fatalf("--platform: %+v", pinned.Warnings)
	}
	if w := warningOf(pinned, "arm_base_image"); w == nil || !strings.Contains(w.Message, "use `alpine:3.20` instead") {
		t.Fatalf("arm64v8/: %+v", pinned.Warnings)
	}
	if w := warningOf(app(t, res, "base"), "arm_base_image"); w == nil || !strings.Contains(w.Message, "`docker.io/arm32v7/node:20-slim`") {
		t.Fatalf("arm32v7/: %+v", app(t, res, "base").Warnings)
	}
	if ws := app(t, res, "cross").Warnings; len(ws) != 0 {
		t.Fatalf("a cross-build is fine: %+v", ws)
	}
	dl := warningOf(app(t, res, "dl"), "arm_download")
	if dl == nil || !strings.Contains(dl.Message, "`https://releases.example.com/v1/tool-linux-aarch64`") ||
		strings.Contains(dl.Message, "secret") || strings.Contains(dl.Message, "token") {
		t.Fatalf("download in a Dockerfile, quoted without its password or query: %+v", dl)
	}
	api := app(t, res, "api")
	if w := warningOf(api, "arm_download"); w == nil || w.File != "api/scripts/setup.sh" || api.warnings("arm_download") != 1 {
		t.Fatalf("scripts: only setup.sh downloads ARM only: %+v", api.Warnings)
	}
	var compose []Finding
	for _, w := range res.Warnings {
		if w.Code == "arm_compose" {
			compose = append(compose, w)
		}
	}
	if len(compose) != 1 || compose[0].File != "docker-compose.yml" || !strings.Contains(compose[0].Message, "`platform: linux/arm64/v8`") {
		t.Fatalf("compose: %+v", res.Warnings)
	}
}

// A repository with nothing ARM about it gets no such warning.
func TestNoArmChoices(t *testing.T) {
	res := run(t, mapRepo{
		"Dockerfile":         "FROM node:20-alpine\nRUN wget https://example.com/charm/armory.tar.gz\nCMD [\"node\", \"i.js\"]\n",
		"start.sh":           "exec node i.js\n",
		"docker-compose.yml": "services:\n  app:\n    build: .\n",
	})
	if ws := app(t, res, "").Warnings; len(ws) != 0 {
		t.Fatalf("%+v", ws)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("%+v", res.Warnings)
	}
}
