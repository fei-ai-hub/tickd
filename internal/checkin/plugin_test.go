package checkin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePlugin(t *testing.T, root, id, manifest string) string {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('ok')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadPluginAndCommand(t *testing.T) {
	root := t.TempDir()
	dir := writePlugin(t, root, "v2ex", `{
		"id": "v2ex",
		"name": "V2EX",
		"description": "daily check-in",
		"entry": "checkin.py",
		"args": ["--json"],
		"timeout_seconds": 120,
		"schedule": {"cron": "30 9,10 * * *", "timezone": "Asia/Shanghai"},
		"fields": [
			{"key": "V2EX_COOKIE", "label": "Cookie", "type": "textarea", "required": true, "secret": true}
		]
	}`)

	plugins, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plugins) != 1 {
		t.Fatalf("plugins = %d", len(plugins))
	}
	plugin := plugins[0]
	if plugin.ID != "v2ex" || plugin.Interpreter != "python3" || plugin.Schedule.Timezone != "Asia/Shanghai" {
		t.Fatalf("plugin = %+v", plugin)
	}
	if len(plugin.Fields) != 1 || !plugin.Fields[0].Secret || plugin.Fields[0].Type != "textarea" {
		t.Fatalf("fields = %+v", plugin.Fields)
	}
	command := plugin.Command()
	entry := "'" + filepath.Join(dir, "checkin.py") + "'"
	for _, want := range []string{"exec", "'python3'", entry, "'--json'"} {
		if !strings.Contains(command, want) {
			t.Fatalf("command %q missing %q", command, want)
		}
	}
	if found, ok := Find(plugins, "v2ex"); !ok || found.ID != "v2ex" {
		t.Fatalf("find = %+v ok=%v", found, ok)
	}
}

func TestLoadSkipsDirectoriesWithoutManifest(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	plugins, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plugins) != 0 {
		t.Fatalf("plugins = %+v", plugins)
	}
}

func TestLoadMissingDirectoryIsEmpty(t *testing.T) {
	plugins, err := Load(filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Fatal(err)
	}
	if len(plugins) != 0 {
		t.Fatalf("plugins = %+v", plugins)
	}
}

func TestRejectsEntryTraversal(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "bad", `{
		"id": "bad", "name": "Bad", "entry": "../outside.py",
		"schedule": {"cron": "0 9 * * *"}
	}`)
	if _, err := Load(root); err == nil {
		t.Fatal("expected traversal to fail")
	}
}

func TestRejectsDuplicateFieldKeys(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "bad", `{
		"id": "bad", "name": "Bad", "entry": "checkin.py",
		"schedule": {"cron": "0 9 * * *"},
		"fields": [
			{"key": "A", "label": "A"},
			{"key": "A", "label": "B"}
		]
	}`)
	if _, err := Load(root); err == nil {
		t.Fatal("expected duplicate field key to fail")
	}
}

func TestRejectsReservedFieldKey(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "bad", `{
		"id": "bad", "name": "Bad", "entry": "checkin.py",
		"schedule": {"cron": "0 9 * * *"},
		"fields": [{"key": "TICKD_ADMIN_KEY", "label": "Bad"}]
	}`)
	if _, err := Load(root); err == nil {
		t.Fatal("expected reserved field key to fail")
	}
}

func TestRejectsInvalidSchedule(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "bad", `{
		"id": "bad", "name": "Bad", "entry": "checkin.py",
		"schedule": {"cron": "not a cron", "timezone": "UTC"}
	}`)
	if _, err := Load(root); err == nil {
		t.Fatal("expected invalid cron to fail")
	}
}

func TestRejectsGeneratedFileKeyCollision(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "bad", `{
		"id": "bad", "name": "Bad", "entry": "checkin.py",
		"schedule": {"cron": "0 9 * * *"},
		"fields": [
			{"key": "A", "label": "A", "secret": true, "file": true},
			{"key": "A_FILE", "label": "Collision"}
		]
	}`)
	if _, err := Load(root); err == nil {
		t.Fatal("expected generated _FILE collision to fail")
	}
}

func TestLoadLenientSkipsBrokenPlugin(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "v2ex", `{
		"id": "v2ex", "name": "V2EX", "entry": "checkin.py",
		"schedule": {"cron": "0 9 * * *"}
	}`)
	badDir := filepath.Join(root, "bad")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "plugin.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}

	plugins, warnings, err := LoadLenient(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plugins) != 1 || plugins[0].ID != "v2ex" || len(warnings) != 1 {
		t.Fatalf("plugins = %+v warnings=%v", plugins, warnings)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("strict Load should fail on a broken plugin")
	}
}

func TestRepositoryV2exPlugin(t *testing.T) {
	plugins, err := Load("../../checkins")
	if err != nil {
		t.Fatal(err)
	}
	plugin, ok := Find(plugins, "v2ex")
	if !ok {
		t.Fatal("v2ex plugin not found")
	}
	if len(plugin.Fields) != 1 || plugin.Fields[0].Key != "V2EX_COOKIE" || !plugin.Fields[0].File {
		t.Fatalf("fields = %+v", plugin.Fields)
	}
	if plugin.Command() == "" {
		t.Fatal("empty command")
	}
}

func TestLoadTypedFields(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "typed", `{
		"id": "typed", "name": "Typed", "entry": "checkin.py",
		"schedule": {"cron": "0 9 * * *"},
		"fields": [
			{
				"key": "MODE", "label": "Mode", "type": "select", "default": "a",
				"options": [
					{"value": "a", "label": "Option A"},
					{"value": "b", "label": "Option B"}
				]
			},
			{"key": "ENABLED", "label": "Enabled", "type": "checkbox", "default": "TRUE"},
			{"key": "NOTE", "label": "Note", "default": "hello"}
		]
	}`)
	plugins, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plugins) != 1 || len(plugins[0].Fields) != 3 {
		t.Fatalf("plugins = %+v", plugins)
	}
	fields := plugins[0].Fields
	if fields[0].Type != "select" || fields[0].Default != "a" || len(fields[0].Options) != 2 ||
		fields[0].Options[0].Value != "a" || fields[0].Options[0].Label != "Option A" ||
		fields[0].Options[1].Value != "b" {
		t.Fatalf("select field = %+v", fields[0])
	}
	if fields[1].Type != "checkbox" || fields[1].Default != "true" || len(fields[1].Options) != 0 {
		t.Fatalf("checkbox field = %+v", fields[1])
	}
	if fields[2].Type != "text" || fields[2].Default != "hello" {
		t.Fatalf("text field = %+v", fields[2])
	}
}

func TestRejectsInvalidTypedFields(t *testing.T) {
	cases := []struct {
		name   string
		fields string
	}{
		{name: "select without options", fields: `[{"key":"MODE","label":"Mode","type":"select"}]`},
		{name: "select duplicate option", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":"a","label":"A"},{"value":"a","label":"A2"}]}]`},
		{name: "select empty option value", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":" ","label":"A"}]}]`},
		{name: "select empty option label", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":"a","label":" "}]}]`},
		{name: "select default not in options", fields: `[{"key":"MODE","label":"Mode","type":"select","default":"c","options":[{"value":"a","label":"A"}]}]`},
		{name: "options on text", fields: `[{"key":"MODE","label":"Mode","options":[{"value":"a","label":"A"}]}]`},
		{name: "empty options on text", fields: `[{"key":"MODE","label":"Mode","options":[]}]`},
		{name: "checkbox options", fields: `[{"key":"FLAG","label":"Flag","type":"checkbox","options":[{"value":"true","label":"Yes"}]}]`},
		{name: "empty options on checkbox", fields: `[{"key":"FLAG","label":"Flag","type":"checkbox","options":[]}]`},
		{name: "checkbox invalid default", fields: `[{"key":"FLAG","label":"Flag","type":"checkbox","default":"yes"}]`},
		{name: "secret select rejected", fields: `[{"key":"MODE","label":"Mode","type":"select","secret":true,"options":[{"value":"a","label":"A"}]}]`},
		{name: "secret checkbox rejected", fields: `[{"key":"FLAG","label":"Flag","type":"checkbox","secret":true}]`},
		{name: "secret default rejected", fields: `[{"key":"TOKEN","label":"Token","type":"password","secret":true,"default":"x"}]`},
		{name: "secret whitespace default rejected", fields: `[{"key":"TOKEN","label":"Token","type":"password","secret":true,"default":"   "}]`},
		{name: "default with nul", fields: `[{"key":"NOTE","label":"Note","default":"a\u0000b"}]`},
		{name: "default too long", fields: `[{"key":"NOTE","label":"Note","default":"` + strings.Repeat("a", maxFieldDefaultBytes+1) + `"}]`},
		{name: "option value too long", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":"` + strings.Repeat("a", maxOptionValueBytes+1) + `","label":"A"}]}]`},
		{name: "option label too long", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":"a","label":"` + strings.Repeat("a", maxOptionLabelBytes+1) + `"}]}]`},
		{name: "option label with nul", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":"a","label":"a\u0000b"}]}]`},
		{name: "option value with nul", fields: `[{"key":"MODE","label":"Mode","type":"select","options":[{"value":"a\u0000b","label":"A"}]}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePlugin(t, root, "bad", `{
				"id": "bad", "name": "Bad", "entry": "checkin.py",
				"schedule": {"cron": "0 9 * * *"},
				"fields": `+tc.fields+`
			}`)
			if _, err := Load(root); err == nil {
				t.Fatal("expected manifest validation error")
			}
		})
	}
}

func TestRepositoryNodeSeekPluginTypedFields(t *testing.T) {
	plugins, err := Load("../../checkins")
	if err != nil {
		t.Fatal(err)
	}
	plugin, ok := Find(plugins, "nodeseek")
	if !ok {
		t.Fatal("nodeseek plugin not found")
	}
	var random *Field
	for i := range plugin.Fields {
		if plugin.Fields[i].Key == "NODESEEK_RANDOM" {
			random = &plugin.Fields[i]
			break
		}
	}
	if random == nil {
		t.Fatal("NODESEEK_RANDOM field not found")
	}
	if random.Type != "select" || random.Default != "true" || len(random.Options) != 2 {
		t.Fatalf("NODESEEK_RANDOM = %+v", *random)
	}
	if random.Options[0].Value != "true" || random.Options[1].Value != "false" {
		t.Fatalf("NODESEEK_RANDOM options = %+v", random.Options)
	}
}
