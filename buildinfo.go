package main

// Build and deployment metadata: what is running, from which commit, in which
// HVO environment, and whether tracing/RUM are switched on.

import (
	"net/url"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
)

// Overridable with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = ""
)

var pseudoVersionCommit = regexp.MustCompile(`-([0-9a-f]{7,40})$`)

type buildInfo struct {
	Version       string `json:"version"`
	Commit        string `json:"commit,omitempty"`
	CommitShort   string `json:"commit_short,omitempty"`
	CommitTime    string `json:"commit_time,omitempty"`
	GoVersion     string `json:"go_version"`
	Module        string `json:"module,omitempty"`
	ModuleVersion string `json:"module_version,omitempty"`
	Dirty         bool   `json:"dirty"`
	Environment   string `json:"environment,omitempty"`
	Tracing       bool   `json:"tracing"`
	RUM           bool   `json:"rum"`
	StartTime     string `json:"start_time,omitempty"`
	Uptime        string `json:"uptime,omitempty"`
	TestEndpoints bool   `json:"test_endpoints"`
	Chaos         bool   `json:"chaos"`
}

func currentBuildInfo() buildInfo {
	b := buildInfo{
		Version: version,
		Commit:  commit,
	}

	// Module and VCS data are embedded by the Go toolchain when available.
	if bi, ok := debug.ReadBuildInfo(); ok && bi != nil {
		b.Module = bi.Main.Path
		b.ModuleVersion = bi.Main.Version
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if b.Commit == "" {
					b.Commit = s.Value
				}
			case "vcs.time":
				b.CommitTime = s.Value
			case "vcs.modified":
				b.Dirty = s.Value == "true"
			}
		}
	}

	// HVO builds from a module archive, so .git is absent and only a
	// pseudo-version such as v0.0.0-20261128173050-192ed7b74297 remains.
	if b.Commit == "" && b.ModuleVersion != "" {
		if m := pseudoVersionCommit.FindStringSubmatch(b.ModuleVersion); m != nil {
			b.Commit = m[1]
		}
	}
	// Explicit overrides win over inferred values.
	if v := firstEnv("DEEPSIGHT_COMMIT", "SOURCE_COMMIT", "GIT_COMMIT", "HVO_COMMIT"); v != "" {
		b.Commit = v
	}
	if v := firstEnv("DEEPSIGHT_VERSION", "VERSION"); v != "" {
		b.Version = v
	} else if b.Version == "dev" && b.ModuleVersion != "" && b.ModuleVersion != "(devel)" {
		b.Version = b.ModuleVersion
	}

	if len(b.Commit) >= 7 {
		b.CommitShort = b.Commit[:7]
	} else {
		b.CommitShort = b.Commit
	}

	b.GoVersion = runtime.Version()
	b.Environment = firstEnv("DEEPSIGHT_ENV", "HVO_ENVIRONMENT", "HVO_ENV", otelResourceAttribute("deployment.environment.name"), otelResourceAttribute("deployment.environment"))
	b.Tracing = os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != ""
	b.RUM = os.Getenv("HVO_RUM_TOKEN") != "" &&
		os.Getenv("HVO_RUM_COLLECT_URL") != "" &&
		strings.HasPrefix(os.Getenv("HVO_RUM_SCRIPT_URL"), "https://")
	b.TestEndpoints = testEndpointsEnabled()
	b.Chaos = chaosEnabled()

	return b
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// otelResourceAttribute reads one key from OTEL_RESOURCE_ATTRIBUTES
// ("k=v,k=v", values percent-encoded per the OpenTelemetry spec).
func otelResourceAttribute(key string) string {
	for _, pair := range strings.Split(os.Getenv("OTEL_RESOURCE_ATTRIBUTES"), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || k != key {
			continue
		}
		if unescaped, err := url.QueryUnescape(v); err == nil {
			return unescaped
		}
		return v
	}
	return ""
}
