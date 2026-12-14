package smoke_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lengzhao/agentkit"
	"github.com/lengzhao/agentkit/runtime/skill"
	_ "github.com/lengzhao/agentkit/skills/agentkit/assets" // register demo_echo
	"github.com/lengzhao/agentkit/testing/agenttest"
	"github.com/lengzhao/agentkit/testing/presettest"
)

func TestSmokeSkillBundles(t *testing.T) {
	root := filepath.Join(agenttest.RepoRoot(t), "skills")
	dirs, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`\]\(([^ )"\n]+)\)`)
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		t.Run(dir.Name(), func(t *testing.T) {
			base := filepath.Join(root, dir.Name())
			err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() || (filepath.Ext(path) != ".md" && filepath.Ext(path) != ".json") {
					return nil
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if filepath.Ext(path) == ".json" {
					if !json.Valid(raw) {
						t.Errorf("invalid JSON: %s", path)
					}
					return nil
				}
				for _, match := range link.FindAllStringSubmatch(string(raw), -1) {
					target, _, _ := strings.Cut(match[1], "#")
					if target == "" || strings.Contains(target, "://") {
						continue
					}
					dest := filepath.Join(filepath.Dir(path), target)
					rel, err := filepath.Rel(base, dest)
					if err != nil || !filepath.IsLocal(rel) {
						t.Errorf("%s links outside bundle: %s", path, target)
						continue
					}
					if _, err := os.Stat(dest); err != nil {
						t.Error(err)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(base, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := skill.ParseFile(string(raw), skill.ParseOptions{DirName: dir.Name()})
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(parsed.Content) == "" {
				t.Error("empty skill")
			}
		})
	}
}

func TestSmokeSkillExamples(t *testing.T) {
	const assets = "skills/agentkit/assets/"
	result := presettest.RunOnce(t, "hello", assets+"chat.yaml", assets+"assistant.yaml", assets+"demo.yaml")
	events := agenttest.SessionEvents(t, t.Context(), result.Store, result.SessionID)
	agenttest.AssertEventAtLeast(t, events, agentkit.EventTurnEnd, 1)
	result = presettest.RunOnce(t, "repeat hello", assets+"chat.yaml", assets+"assistant.yaml", assets+"echo.yaml", assets+"demo-echo.yaml")
	events = agenttest.SessionEvents(t, t.Context(), result.Store, result.SessionID)
	agenttest.AssertToolResultContains(t, events, "call-echo", "hello")
}
