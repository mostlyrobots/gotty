package server

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sorenisanerd/gotty/pkg/homedir"
)

// PluginResources defines runtime resource constraints for a container plugin.
type PluginResources struct {
	Memory    string `json:"memory,omitempty"`
	CPUs      string `json:"cpus,omitempty"`
	PIDsLimit int    `json:"pids_limit,omitempty"`
	ShmSize   string `json:"shm_size,omitempty"`
}

// ContainerPlugin defines a declarative container environment loaded from */plugin.yaml at startup.
type ContainerPlugin struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Icon        string            `json:"icon"`
	Order       int               `json:"order"`
	Enabled     bool              `json:"enabled"`
	Image       string            `json:"image"`
	Shell       string            `json:"shell"`
	Resources   PluginResources   `json:"resources"`
	Devices     []string          `json:"devices,omitempty"`
	Mounts      []string          `json:"mounts,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
}

// PluginRegistry stores the ordered set of enabled container plugins discovered at daemon startup.
type PluginRegistry struct {
	plugins []ContainerPlugin
	byID    map[string]ContainerPlugin
}

// SynthesizedSandboxPlugin returns the built-in fallback "sandbox" plugin used when
// zero plugins are discovered on disk so standalone invocations and unit tests keep working.
func SynthesizedSandboxPlugin(containerImage string) ContainerPlugin {
	img := strings.TrimSpace(containerImage)
	if img == "" || img == "alpine:latest" {
		img = "gotty-sandbox:latest"
	}
	return ContainerPlugin{
		ID:          "sandbox",
		Name:        "Sandbox Shell",
		Description: "Lightweight Ubuntu CLI container",
		Icon:        "box",
		Order:       10,
		Enabled:     true,
		Image:       img,
		Shell:       "/bin/bash",
		Resources: PluginResources{
			Memory:    "2g",
			CPUs:      "2",
			PIDsLimit: 512,
			ShmSize:   "256m",
		},
		Mounts: []string{"/usr/local/bin/godl:/usr/local/bin/godl:ro"},
		Env:    map[string]string{},
	}
}

// NewPluginRegistryFromSlice builds a PluginRegistry from an explicit slice of plugins
// (used in tests or programmatic initialization), synthesizing a fallback "sandbox" plugin if empty.
func NewPluginRegistryFromSlice(plugins []ContainerPlugin, fallbackImage string) *PluginRegistry {
	reg := &PluginRegistry{
		byID: make(map[string]ContainerPlugin),
	}
	for _, p := range plugins {
		id := strings.ToLower(strings.TrimSpace(p.ID))
		if id == "" || id == "host" || !isValidPluginID(id) {
			continue
		}
		p.ID = id
		if p.Name == "" {
			p.Name = p.ID
		}
		if p.Icon == "" {
			p.Icon = "box"
		}
		if p.Shell == "" {
			p.Shell = "/bin/bash"
		}
		if p.Env == nil {
			p.Env = map[string]string{}
		}
		if _, exists := reg.byID[id]; exists {
			continue
		}
		reg.byID[id] = p
		reg.plugins = append(reg.plugins, p)
	}

	sort.Slice(reg.plugins, func(i, j int) bool {
		if reg.plugins[i].Order != reg.plugins[j].Order {
			return reg.plugins[i].Order < reg.plugins[j].Order
		}
		return reg.plugins[i].ID < reg.plugins[j].ID
	})

	if len(reg.plugins) == 0 {
		fb := SynthesizedSandboxPlugin(fallbackImage)
		reg.plugins = []ContainerPlugin{fb}
		reg.byID[fb.ID] = fb
	}

	return reg
}

// NewPluginRegistry discovers */plugin.yaml files at startup, filters by enabled: true and
// enabledPlugins (if non-empty), sorts by order then id, and synthesizes a fallback "sandbox"
// plugin if zero plugins are discovered.
func NewPluginRegistry(pluginsDir string, enabledPlugins string, fallbackImage string) *PluginRegistry {
	dirs := resolvePluginDirs(pluginsDir)
	discovered := discoverPluginsInDirs(dirs)

	if len(discovered) == 0 {
		fb := SynthesizedSandboxPlugin(fallbackImage)
		return NewPluginRegistryFromSlice([]ContainerPlugin{fb}, fallbackImage)
	}

	allowSet := parseEnabledPluginSet(enabledPlugins)
	var active []ContainerPlugin
	for _, p := range discovered {
		if !p.Enabled {
			continue
		}
		if len(allowSet) > 0 && !allowSet[p.ID] {
			continue
		}
		active = append(active, p)
	}

	return NewPluginRegistryFromSlice(active, fallbackImage)
}

// List returns a copy of all enabled plugins in sorted display order.
func (r *PluginRegistry) List() []ContainerPlugin {
	if r == nil || len(r.plugins) == 0 {
		return []ContainerPlugin{SynthesizedSandboxPlugin("")}
	}
	out := make([]ContainerPlugin, len(r.plugins))
	copy(out, r.plugins)
	return out
}

// Get looks up an enabled plugin by ID (case-insensitive).
func (r *PluginRegistry) Get(id string) (ContainerPlugin, bool) {
	if r == nil {
		if strings.EqualFold(strings.TrimSpace(id), "sandbox") {
			return SynthesizedSandboxPlugin(""), true
		}
		return ContainerPlugin{}, false
	}
	key := strings.ToLower(strings.TrimSpace(id))
	p, ok := r.byID[key]
	return p, ok
}

// DefaultPlugin returns the first enabled plugin (by default "sandbox").
func (r *PluginRegistry) DefaultPlugin() ContainerPlugin {
	if r == nil || len(r.plugins) == 0 {
		return SynthesizedSandboxPlugin("")
	}
	return r.plugins[0]
}

func resolvePluginDirs(pluginsDir string) []string {
	trimmed := strings.TrimSpace(pluginsDir)
	if trimmed != "" {
		var dirs []string
		for _, part := range strings.Split(trimmed, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				dirs = append(dirs, homedir.Expand(p))
			}
		}
		return dirs
	}

	var candidates []string
	if wd, err := os.Getwd(); err == nil && wd != "" {
		candidates = append(candidates, filepath.Join(wd, "plugins"))
	} else {
		candidates = append(candidates, "plugins")
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		exePlugins := filepath.Join(filepath.Dir(exe), "plugins")
		if len(candidates) == 0 || filepath.Clean(exePlugins) != filepath.Clean(candidates[0]) {
			candidates = append(candidates, exePlugins)
		}
	}
	candidates = append(candidates, "/usr/local/share/gotty/plugins")

	for _, dir := range candidates {
		if dirHasPluginYAML(dir) {
			return []string{dir}
		}
	}
	return nil
}

func dirHasPluginYAML(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		manifestPath := filepath.Join(dir, entry.Name(), "plugin.yaml")
		if info, err := os.Stat(manifestPath); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func discoverPluginsInDirs(dirs []string) []ContainerPlugin {
	seen := make(map[string]bool)
	var out []ContainerPlugin

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			manifestPath := filepath.Join(dir, entry.Name(), "plugin.yaml")
			data, err := os.ReadFile(manifestPath)
			if err != nil {
				continue
			}
			plugin, err := ParsePluginYAML(string(data))
			if err != nil {
				log.Printf("plugins: skipping invalid %s: %v", manifestPath, err)
				continue
			}
			if seen[plugin.ID] {
				continue
			}
			seen[plugin.ID] = true
			out = append(out, plugin)
		}
	}
	return out
}

func parseEnabledPluginSet(enabledPlugins string) map[string]bool {
	set := make(map[string]bool)
	for _, part := range strings.Split(enabledPlugins, ",") {
		id := strings.ToLower(strings.TrimSpace(part))
		if id != "" {
			set[id] = true
		}
	}
	return set
}

func isValidPluginID(id string) bool {
	if id == "" || id == "host" {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		isLowerAlpha := ch >= 'a' && ch <= 'z'
		isDigit := ch >= '0' && ch <= '9'
		if i == 0 {
			if !isLowerAlpha && !isDigit {
				return false
			}
			continue
		}
		if !isLowerAlpha && !isDigit && ch != '-' && ch != '_' {
			return false
		}
	}
	return true
}

// ParsePluginYAML parses a plugin.yaml manifest using the standard library scanner.
func ParsePluginYAML(input string) (ContainerPlugin, error) {
	plugin := ContainerPlugin{
		Icon:    "box",
		Enabled: true,
		Shell:   "/bin/bash",
		Env:     make(map[string]string),
	}

	section := ""
	scanner := bufio.NewScanner(strings.NewReader(input))
	for scanner.Scan() {
		raw := scanner.Text()
		line := stripPluginYAMLComment(raw)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == "---" {
			continue
		}

		isIndented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")

		// Handle YAML sequence items ("- value") under devices: or mounts:
		if (section == "devices" || section == "mounts") && (trimmed == "-" || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "-\t")) {
			item := unquotePluginYAML(strings.TrimSpace(trimmed[1:]))
			if item != "" {
				if section == "devices" {
					plugin.Devices = append(plugin.Devices, item)
				} else {
					plugin.Mounts = append(plugin.Mounts, item)
				}
			}
			continue
		}

		parts := strings.SplitN(trimmed, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := unquotePluginYAML(strings.TrimSpace(parts[0]))
		rawVal := strings.TrimSpace(parts[1])
		val := unquotePluginYAML(rawVal)

		if !isIndented {
			switch key {
			case "resources":
				if rawVal == "" {
					section = "resources"
				} else {
					section = ""
				}
			case "devices":
				if rawVal == "" {
					section = "devices"
				} else {
					section = ""
					plugin.Devices = append(plugin.Devices, parseInlineYAMLList(rawVal)...)
				}
			case "mounts":
				if rawVal == "" {
					section = "mounts"
				} else {
					section = ""
					plugin.Mounts = append(plugin.Mounts, parseInlineYAMLList(rawVal)...)
				}
			case "env":
				if rawVal == "" {
					section = "env"
				} else {
					section = ""
					for k, v := range parseInlineYAMLMap(rawVal) {
						plugin.Env[k] = v
					}
				}
			default:
				section = ""
				switch key {
				case "id":
					plugin.ID = strings.ToLower(strings.TrimSpace(val))
				case "name":
					plugin.Name = val
				case "description":
					plugin.Description = val
				case "icon":
					if val != "" {
						plugin.Icon = val
					}
				case "order":
					if n, err := strconv.Atoi(val); err == nil {
						plugin.Order = n
					}
				case "enabled":
					if b, err := strconv.ParseBool(val); err == nil {
						plugin.Enabled = b
					}
				case "image":
					plugin.Image = strings.TrimSpace(val)
				case "shell":
					if strings.TrimSpace(val) != "" {
						plugin.Shell = strings.TrimSpace(val)
					}
				}
			}
			continue
		}

		switch section {
		case "resources":
			switch key {
			case "memory":
				plugin.Resources.Memory = val
			case "cpus":
				plugin.Resources.CPUs = val
			case "pids_limit":
				if n, err := strconv.Atoi(val); err == nil {
					plugin.Resources.PIDsLimit = n
				}
			case "shm_size":
				plugin.Resources.ShmSize = val
			}
		case "env":
			if key != "" {
				plugin.Env[key] = val
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return ContainerPlugin{}, err
	}

	if !isValidPluginID(plugin.ID) {
		return ContainerPlugin{}, fmt.Errorf("invalid or missing plugin id %q", plugin.ID)
	}
	if plugin.Image == "" {
		return ContainerPlugin{}, fmt.Errorf("plugin %q missing image", plugin.ID)
	}
	if plugin.Name == "" {
		plugin.Name = plugin.ID
	}
	return plugin, nil
}

func stripPluginYAMLComment(s string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if ch == '#' && !inSingle && !inDouble {
			return s[:i]
		}
	}
	return s
}

func unquotePluginYAML(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func parseInlineYAMLList(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
		return nil
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	if inner == "" {
		return nil
	}
	var items []string
	for _, tok := range splitRespectingQuotes(inner, ',') {
		val := unquotePluginYAML(strings.TrimSpace(tok))
		if val != "" {
			items = append(items, val)
		}
	}
	return items
}

func parseInlineYAMLMap(raw string) map[string]string {
	out := make(map[string]string)
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return out
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	if inner == "" {
		return out
	}
	for _, tok := range splitRespectingQuotes(inner, ',') {
		kv := strings.SplitN(tok, ":", 2)
		if len(kv) != 2 {
			continue
		}
		k := unquotePluginYAML(strings.TrimSpace(kv[0]))
		v := unquotePluginYAML(strings.TrimSpace(kv[1]))
		if k != "" {
			out[k] = v
		}
	}
	return out
}

func splitRespectingQuotes(s string, sep byte) []string {
	var parts []string
	start := 0
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if ch == sep && !inSingle && !inDouble {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}
