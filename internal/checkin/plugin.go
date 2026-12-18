// Package checkin discovers check-in site plugins from a directory.
//
// A plugin is a directory containing plugin.json and an entry file. Plugins are
// trusted host-side files: they are discovered from TICKD_CHECKIN_DIR, never
// uploaded through the API.
package checkin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"tickd/internal/schedule"
)

// ManifestName is the per-plugin manifest filename.
const ManifestName = "plugin.json"

const (
	defaultInterpreter    = "python3"
	defaultTimeoutSeconds = 120
	maxDescriptionBytes   = 4096
	maxFieldHelpBytes     = 2048
	maxArgBytes           = 1024
	maxFieldDefaultBytes  = 4096
	maxFieldOptions       = 100
	maxOptionValueBytes   = 512
	maxOptionLabelBytes   = 512
)

var (
	pluginIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	envKeyPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	tokenPattern    = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
)

// Option is one selectable value for a select field.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Field describes one custom input rendered by the check-in page.
type Field struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Help        string   `json:"help,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Secret      bool     `json:"secret,omitempty"`
	File        bool     `json:"file,omitempty"`
	Default     string   `json:"default,omitempty"`
	Options     []Option `json:"options,omitempty"`
}

// Schedule is the default cron schedule for a plugin.
type Schedule struct {
	Cron     string `json:"cron"`
	Timezone string `json:"timezone,omitempty"`
}

// Plugin is a discovered check-in site definition.
type Plugin struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Entry          string   `json:"entry"`
	Interpreter    string   `json:"interpreter,omitempty"`
	Args           []string `json:"args,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	Schedule       Schedule `json:"schedule"`
	Fields         []Field  `json:"fields"`
	Dir            string   `json:"-"`
}

// Load discovers and validates plugins in dir. A missing directory is treated
// as an empty plugin directory. Any invalid plugin makes Load fail; callers
// that need to keep serving valid plugins should use LoadLenient.
func Load(dir string) ([]Plugin, error) {
	plugins, warnings, err := LoadLenient(dir)
	if err != nil {
		return nil, err
	}
	if len(warnings) > 0 {
		return nil, fmt.Errorf("invalid checkin plugin(s): %s", strings.Join(warnings, "; "))
	}
	return plugins, nil
}

// LoadLenient discovers valid plugins and returns warnings for directories
// that contain a broken manifest or entry file. A single broken plugin does not
// hide the rest of the catalog.
func LoadLenient(dir string) ([]Plugin, []string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, nil, errors.New("checkin directory is required")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve checkin directory: %w", err)
	}
	entries, err := os.ReadDir(absDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read checkin directory: %w", err)
	}

	plugins := make([]Plugin, 0, len(entries))
	warnings := make([]string, 0)
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		pluginDir := filepath.Join(absDir, entry.Name())
		manifestPath := filepath.Join(pluginDir, ManifestName)
		data, err := os.ReadFile(manifestPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: read manifest: %v", entry.Name(), err))
			continue
		}
		var plugin Plugin
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&plugin); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: parse manifest: %v", entry.Name(), err))
			continue
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			warnings = append(warnings, fmt.Sprintf("%s: manifest must contain a single JSON object", entry.Name()))
			continue
		}
		if err := validate(pluginDir, entry.Name(), &plugin); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", entry.Name(), err))
			continue
		}
		plugins = append(plugins, plugin)
	}
	sort.Slice(plugins, func(i, j int) bool { return plugins[i].ID < plugins[j].ID })
	return plugins, warnings, nil
}

// Find returns a plugin by ID from a loaded list.
func Find(plugins []Plugin, id string) (Plugin, bool) {
	for _, plugin := range plugins {
		if plugin.ID == id {
			return plugin, true
		}
	}
	return Plugin{}, false
}

// Command returns the shell command that runs the plugin entry.
func (p Plugin) Command() string {
	parts := []string{"exec", shellQuote(p.Interpreter), shellQuote(filepath.Join(p.Dir, p.Entry))}
	for _, arg := range p.Args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

func validate(pluginDir, dirName string, plugin *Plugin) error {
	plugin.Dir = pluginDir
	if plugin.ID == "" {
		plugin.ID = dirName
	}
	if plugin.ID != dirName {
		return fmt.Errorf("id %q must match directory name %q", plugin.ID, dirName)
	}
	if !pluginIDPattern.MatchString(plugin.ID) {
		return fmt.Errorf("id must match %s", pluginIDPattern.String())
	}
	plugin.Name = strings.TrimSpace(plugin.Name)
	if plugin.Name == "" {
		return errors.New("name is required")
	}
	if len(plugin.Name) > 128 {
		return errors.New("name must not exceed 128 bytes")
	}
	plugin.Description = strings.TrimSpace(plugin.Description)
	if len(plugin.Description) > maxDescriptionBytes {
		return fmt.Errorf("description must not exceed %d bytes", maxDescriptionBytes)
	}

	entry, err := safeEntryPath(pluginDir, plugin.Entry)
	if err != nil {
		return err
	}
	plugin.Entry = entry

	if plugin.Interpreter == "" {
		plugin.Interpreter = defaultInterpreter
	}
	if !tokenPattern.MatchString(plugin.Interpreter) {
		return fmt.Errorf("interpreter %q contains unsupported characters", plugin.Interpreter)
	}
	if plugin.TimeoutSeconds == 0 {
		plugin.TimeoutSeconds = defaultTimeoutSeconds
	}
	if plugin.TimeoutSeconds < 1 || plugin.TimeoutSeconds > 86400 {
		return errors.New("timeout_seconds must be between 1 and 86400")
	}
	for i, arg := range plugin.Args {
		if len(arg) > maxArgBytes {
			return fmt.Errorf("args[%d] must not exceed %d bytes", i, maxArgBytes)
		}
		if strings.ContainsAny(arg, "\x00\r\n") {
			return fmt.Errorf("args[%d] contains a control character", i)
		}
	}
	if strings.TrimSpace(plugin.Schedule.Cron) == "" {
		return errors.New("schedule.cron is required")
	}
	if len(plugin.Schedule.Cron) > 256 {
		return errors.New("schedule.cron is too long")
	}
	plugin.Schedule.Cron = strings.TrimSpace(plugin.Schedule.Cron)
	plugin.Schedule.Timezone = strings.TrimSpace(plugin.Schedule.Timezone)
	if plugin.Schedule.Timezone == "" {
		plugin.Schedule.Timezone = "UTC"
	}
	location, err := time.LoadLocation(plugin.Schedule.Timezone)
	if err != nil {
		return fmt.Errorf("schedule.timezone: %w", err)
	}
	if _, err := schedule.ParseCron(plugin.Schedule.Cron, location); err != nil {
		return fmt.Errorf("schedule.cron: %w", err)
	}

	seen := make(map[string]struct{}, len(plugin.Fields))
	for i := range plugin.Fields {
		field := &plugin.Fields[i]
		field.Key = strings.TrimSpace(field.Key)
		field.Label = strings.TrimSpace(field.Label)
		field.Type = strings.TrimSpace(field.Type)
		if !envKeyPattern.MatchString(field.Key) {
			return fmt.Errorf("fields[%d].key %q is not a valid environment variable name", i, field.Key)
		}
		if strings.HasPrefix(field.Key, "TICKD_") {
			return fmt.Errorf("fields[%d].key %q is reserved", i, field.Key)
		}
		if _, ok := seen[field.Key]; ok {
			return fmt.Errorf("fields[%d].key %q is duplicated", i, field.Key)
		}
		seen[field.Key] = struct{}{}
		if field.Label == "" {
			return fmt.Errorf("fields[%d].label is required", i)
		}
		if field.Type == "" {
			field.Type = "text"
		}
		switch field.Type {
		case "text", "password", "textarea", "select", "checkbox":
		default:
			return fmt.Errorf("fields[%d].type must be text, password, textarea, select or checkbox", i)
		}
		if field.File && !field.Secret {
			return fmt.Errorf("fields[%d].file requires secret: true", i)
		}
		if field.Secret && (field.Type == "select" || field.Type == "checkbox") {
			return fmt.Errorf("fields[%d].secret is only supported for text, password or textarea", i)
		}
		field.Default = strings.TrimSpace(field.Default)
		if field.Secret && field.Default != "" {
			return fmt.Errorf("fields[%d].default is not allowed for secret fields", i)
		}
		if len(field.Default) > maxFieldDefaultBytes {
			return fmt.Errorf("fields[%d].default must not exceed %d bytes", i, maxFieldDefaultBytes)
		}
		if strings.ContainsRune(field.Default, 0) {
			return fmt.Errorf("fields[%d].default contains a NUL byte", i)
		}
		if field.Type == "select" {
			if len(field.Options) == 0 {
				return fmt.Errorf("fields[%d].options is required for select fields", i)
			}
			if len(field.Options) > maxFieldOptions {
				return fmt.Errorf("fields[%d].options must not exceed %d entries", i, maxFieldOptions)
			}
			seenOptions := make(map[string]struct{}, len(field.Options))
			for j := range field.Options {
				option := &field.Options[j]
				option.Value = strings.TrimSpace(option.Value)
				option.Label = strings.TrimSpace(option.Label)
				if option.Value == "" {
					return fmt.Errorf("fields[%d].options[%d].value is required", i, j)
				}
				if option.Label == "" {
					return fmt.Errorf("fields[%d].options[%d].label is required", i, j)
				}
				if len([]byte(option.Value)) > maxOptionValueBytes {
					return fmt.Errorf("fields[%d].options[%d].value must not exceed %d bytes", i, j, maxOptionValueBytes)
				}
				if len([]byte(option.Label)) > maxOptionLabelBytes {
					return fmt.Errorf("fields[%d].options[%d].label must not exceed %d bytes", i, j, maxOptionLabelBytes)
				}
				if strings.ContainsRune(option.Value, 0) || strings.ContainsRune(option.Label, 0) {
					return fmt.Errorf("fields[%d].options[%d] contains a NUL byte", i, j)
				}
				if _, exists := seenOptions[option.Value]; exists {
					return fmt.Errorf("fields[%d].options[%d].value %q is duplicated", i, j, option.Value)
				}
				seenOptions[option.Value] = struct{}{}
			}
			if field.Default != "" {
				if _, ok := seenOptions[field.Default]; !ok {
					return fmt.Errorf("fields[%d].default must match an option value", i)
				}
			}
		} else {
			if len(field.Options) > 0 {
				return fmt.Errorf("fields[%d].options is only supported for select fields", i)
			}
			if field.Type == "checkbox" && field.Default != "" {
				field.Default = strings.ToLower(field.Default)
				if field.Default != "true" && field.Default != "false" {
					return fmt.Errorf("fields[%d].default for checkbox must be true or false", i)
				}
			}
		}
		if len(field.Help) > maxFieldHelpBytes {
			return fmt.Errorf("fields[%d].help must not exceed %d bytes", i, maxFieldHelpBytes)
		}
		if len(field.Placeholder) > 512 {
			return fmt.Errorf("fields[%d].placeholder must not exceed 512 bytes", i)
		}
	}
	for _, field := range plugin.Fields {
		if !field.File {
			continue
		}
		generated := field.Key + "_FILE"
		if _, exists := seen[generated]; exists {
			return fmt.Errorf("field %q conflicts with generated environment variable %q", field.Key, generated)
		}
	}
	return nil
}

func safeEntryPath(pluginDir, entry string) (string, error) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return "", errors.New("entry is required")
	}
	if filepath.IsAbs(entry) || strings.ContainsRune(entry, 0) {
		return "", errors.New("entry must be a relative path")
	}
	clean := filepath.Clean(entry)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("entry must stay inside the plugin directory")
	}
	full := filepath.Join(pluginDir, clean)
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("stat entry: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("entry must be a regular file")
	}
	return clean, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
