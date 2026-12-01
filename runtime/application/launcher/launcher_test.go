package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/application"
	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/pluginkit/build"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lengzhao/agentkit/runtime/application/terminal"
	"github.com/lengzhao/pluginkit/app/configio"
	"github.com/lengzhao/pluginkit/app/launch"
)

type recordingSource struct {
	calls int
	doc   configio.Document
	err   error
}

func (s *recordingSource) Load(context.Context, string) (configio.Document, error) {
	s.calls++
	return s.doc, s.err
}
func TestLauncherHelpAndConfigCommandsDoNotLoadApplication(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"--app-config", "missing", "--help"}, {"config", "dump", "--help"}, {"config"}} {
		source := &recordingSource{err: errors.New("must not load")}
		root, err := New(Config{ProgramName: "agent"}, Deps{Source: source})
		if err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		err = root.Execute(context.Background(), launch.Invocation{Args: args, Out: &out, Err: &stderr})
		if len(args) == 1 && args[0] == "config" {
			var e *terminal.Error
			if !errors.As(err, &e) || e.Code != 2 {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if source.calls != 0 || stderr.Len() == 0 {
			t.Fatalf("help loaded source, args=%v calls=%d err=%q", args, source.calls, &stderr)
		}
	}
}
func TestLauncherSourceErrorsAreNotFlagErrors(t *testing.T) {
	cause := &launch.UsageError{Reason: "source business failure"}
	source := &recordingSource{err: cause}
	root, err := New(Config{ProgramName: "agent"}, Deps{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	err = root.Execute(context.Background(), launch.Invocation{Args: []string{"--app-config", "missing"}, Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
	var e *terminal.Error
	if !errors.As(err, &e) || e.Code != 1 || !errors.Is(err, cause) || source.calls != 1 {
		t.Fatalf("source reclassified: %v", err)
	}
}

type manifestRunner struct{ stops *int }

func (*manifestRunner) Run(context.Context, *build.Result) error { return nil }
func (r *manifestRunner) Stop(context.Context) error             { *r.stops++; return nil }

var manifestFixtureIDs atomic.Int64

func manifestBase(t *testing.T, value int, seen *[]int, stops *int) string {
	t.Helper()
	kind := fmt.Sprintf("runner/manifest-fixture-%d", manifestFixtureIDs.Add(1))
	pluginkit.Register(kind, func(c struct {
		Value int `json:"value"`
	}) (agentkit.Runner, error) {
		*seen = append(*seen, c.Value)
		return &manifestRunner{stops: stops}, nil
	})
	p := filepath.Join(t.TempDir(), "base.yaml")
	if err := os.WriteFile(p, []byte(fmt.Sprintf("runner.default:\n  use: %s\n  config: {value: %d}\n", kind, value)), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestLauncherMainManifestAndExplicitFlagPrecedence(t *testing.T) {
	if _, ok := pluginkit.Lookup(application.Kind); !ok {
		pluginkit.Register(application.Kind, application.New)
	}
	oldLogger := slog.Default()
	defer slog.SetDefault(oldLogger)
	for _, mode := range []string{"manifest", "explicit-base", "explicit-empty-overlay"} {
		t.Run(mode, func(t *testing.T) {
			var seen []int
			stops := 0
			base := manifestBase(t, 1, &seen, &stops)
			other := manifestBase(t, 2, &seen, &stops)
			overlay := filepath.Join(t.TempDir(), "overlay.yaml")
			if err := os.WriteFile(overlay, []byte("runner.default: {config: {value: 3}}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			overlays := "[]"
			if mode == "explicit-empty-overlay" {
				overlays = fmt.Sprintf("[%q]", overlay)
			}
			source := &recordingSource{doc: configio.Document{Data: []byte(fmt.Sprintf("main:\n  use: %s\n  config:\n    basePath: %q\n    overlayPaths: %s\n    logLevel: error\n", application.Kind, base, overlays))}}
			root, err := New(Config{ProgramName: "agent"}, Deps{Source: source})
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--app-config", "main.yaml"}
			want := 1
			if mode == "explicit-base" {
				args = append(args, "-base", other)
				want = 2
			}
			if mode == "explicit-empty-overlay" {
				args = append(args, "-config", "")
			}
			var out, stderr bytes.Buffer
			err = root.Execute(context.Background(), launch.Invocation{Args: args, Out: &out, Err: &stderr})
			if err != nil || source.calls != 1 || !reflect.DeepEqual(seen, []int{want}) || stops != 1 {
				t.Fatalf("%s err=%v seen=%v stop=%d stderr=%s", mode, err, seen, stops, &stderr)
			}
		})
	}
}

type customMain struct{ calls *int }

func (r *customMain) Run(context.Context) error { *r.calls++; return nil }
func TestLauncherCustomMainRejectsOnlyExplicitBuiltinOverrides(t *testing.T) {
	oldLogger := slog.Default()
	defer slog.SetDefault(oldLogger)
	calls := 0
	kind := fmt.Sprintf("test/custom-main-%d", manifestFixtureIDs.Add(1))
	pluginkit.Register(kind, func() (*customMain, error) { return &customMain{calls: &calls}, nil })
	for _, override := range []bool{false, true} {
		source := &recordingSource{doc: configio.Document{Data: []byte(fmt.Sprintf("main: {use: %s}\n", kind))}}
		root, _ := New(Config{ProgramName: "agent"}, Deps{Source: source})
		args := []string{"--app-config", "custom.yaml"}
		if override {
			args = append(args, "-base", "not-used")
		}
		err := root.Execute(context.Background(), launch.Invocation{Args: args, Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
		if override {
			var e *terminal.Error
			if !errors.As(err, &e) || e.Code != 2 {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatal("custom main did not execute exactly once", calls)
	}
}

func TestLauncherRejectsEmptyAppConfigBeforeLoading(t *testing.T) {
	for _, args := range [][]string{{"--app-config="}, {"-manager", "--app-config="}} {
		source := &recordingSource{}
		l, _ := New(Config{}, Deps{Source: source})
		err := l.Execute(context.Background(), launch.Invocation{Args: args})
		var status *terminal.Error
		if !errors.As(err, &status) || status.Code != 2 || source.calls != 0 {
			t.Fatalf("args=%v err=%v loads=%d", args, err, source.calls)
		}
	}
}

func TestMalformedMainIsNotAnOverrideConflict(t *testing.T) {
	for _, use := range []any{nil, "", 42} {
		_, err := configureMain(map[string]any{"main": map[string]any{"use": use}}, map[string]bool{"base": true}, "override", "", "debug")
		if err == nil || errors.Is(err, errIncompatibleOverrides) {
			t.Fatalf("use=%v err=%v", use, err)
		}
	}
}

func TestLauncherRejectsCaseAliasesBeforeRuntimeOverrides(t *testing.T) {
	if _, ok := pluginkit.Lookup(application.Kind); !ok {
		pluginkit.Register(application.Kind, application.New)
	}
	for _, alias := range []string{"basepath", "BasePath", "overlaypaths", "loglevel", "overlaydisplay"} {
		t.Run(alias, func(t *testing.T) {
			var seen []int
			stops := 0
			base := manifestBase(t, 1, &seen, &stops)
			source := &recordingSource{doc: configio.Document{Data: []byte(fmt.Sprintf("main:\n  use: %s\n  config: {%s: null}\n", application.Kind, alias))}}
			l, _ := New(Config{}, Deps{Source: source})
			err := l.Execute(context.Background(), launch.Invocation{Args: []string{"--app-config", "app.yaml", "-base", base, "-config", "", "-log-level", "error"}})
			var status *terminal.Error
			if !errors.As(err, &status) || status.Phase != "load app config" || !strings.Contains(err.Error(), alias) || len(seen) != 0 || stops != 0 {
				t.Fatalf("alias %q reached runtime or lacked safe config error: err=%v runs=%d stops=%d", alias, err, len(seen), stops)
			}
		})
	}
}

func TestMainConfigKeepsPresenceAndUnknownFields(t *testing.T) {
	cfg := map[string]any{"basePath": nil, "overlayPaths": nil, "logLevel": nil, "unknownField": "retained for framework validation"}
	graph := map[string]any{"main": map[string]any{"use": application.Kind, "config": cfg}}
	if _, err := configureMain(graph, nil, "default", "default.yaml", "debug"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"basePath", "overlayPaths", "logLevel"} {
		if value, exists := cfg[key]; !exists || value != nil {
			t.Fatalf("explicit null field %q was removed or changed: %v", key, cfg)
		}
	}
	if cfg["unknownField"] != "retained for framework validation" {
		t.Fatal("framework validation boundary changed", cfg)
	}
	if _, err := configureMain(graph, map[string]bool{"base": true, "config": true, "log-level": true}, "", "", ""); err != nil {
		t.Fatal(err)
	}
	if cfg["basePath"] != "" || cfg["logLevel"] != "" || cfg["overlayDisplay"] != "" {
		t.Fatal("lost explicit empty override", cfg)
	}
}
