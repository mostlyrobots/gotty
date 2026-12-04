package server

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sorenisanerd/gotty/utils"
)

func TestOptions_PluginsFlags(t *testing.T) {
	opts := &Options{}
	if err := utils.ApplyDefaultValues(opts); err != nil {
		t.Fatalf("ApplyDefaultValues failed: %v", err)
	}
	if opts.PluginsDir != "" || opts.EnabledPlugins != "" {
		t.Fatalf("expected empty default PluginsDir and EnabledPlugins, got %q %q", opts.PluginsDir, opts.EnabledPlugins)
	}
	_, mappings, err := utils.GenerateFlags(opts)
	if err != nil {
		t.Fatalf("GenerateFlags failed: %v", err)
	}
	if mappings["plugins-dir"] != "PluginsDir" {
		t.Fatalf("expected flag mapping plugins-dir -> PluginsDir, got %q", mappings["plugins-dir"])
	}
	if mappings["enabled-plugins"] != "EnabledPlugins" {
		t.Fatalf("expected flag mapping enabled-plugins -> EnabledPlugins, got %q", mappings["enabled-plugins"])
	}
}

func TestParsePluginYAML_FullManifests(t *testing.T) {
	sandboxYAML := `
# plugins/container-sandbox/plugin.yaml
id: "sandbox"
name: "Sandbox Shell"
description: "Lightweight Ubuntu CLI container"
icon: "box"                  # "box" | "monitor" | "terminal"
order: 10
enabled: true
image: "gotty-sandbox:latest"
shell: "/bin/bash"
resources:
  memory: "2g"
  cpus: "2"
  pids_limit: 512
  shm_size: "256m"
devices: []
mounts:
  - "/usr/local/bin/godl:/usr/local/bin/godl:ro"   # Skipped automatically if host path missing
env: {}
`
	sandbox, err := ParsePluginYAML(sandboxYAML)
	if err != nil {
		t.Fatalf("ParsePluginYAML(sandbox) failed: %v", err)
	}
	if sandbox.ID != "sandbox" || sandbox.Name != "Sandbox Shell" || sandbox.Icon != "box" || sandbox.Order != 10 || !sandbox.Enabled {
		t.Fatalf("unexpected sandbox metadata: %+v", sandbox)
	}
	if sandbox.Resources.Memory != "2g" || sandbox.Resources.CPUs != "2" || sandbox.Resources.PIDsLimit != 512 || sandbox.Resources.ShmSize != "256m" {
		t.Fatalf("unexpected sandbox resources: %+v", sandbox.Resources)
	}
	if len(sandbox.Devices) != 0 {
		t.Fatalf("expected empty devices, got %v", sandbox.Devices)
	}
	if !reflect.DeepEqual(sandbox.Mounts, []string{"/usr/local/bin/godl:/usr/local/bin/godl:ro"}) {
		t.Fatalf("unexpected sandbox mounts: %v", sandbox.Mounts)
	}

	kdeYAML := `
id: "kdeneon"
name: "KDE Neon Desktop"
description: "Plasma 6 Wayland + Webshine Gateway"
icon: "monitor"
order: 20
enabled: true
image: "gotty-kdeneon:latest"
shell: "/bin/bash"
resources:
  memory: "8g"
  cpus: "4"
  pids_limit: 4096
  shm_size: "2g"
devices:
  - "/dev/dri"
mounts:
  - "/usr/local/bin/godl:/usr/local/bin/godl:ro"
env:
  XDG_SESSION_TYPE: "wayland"
  XDG_CURRENT_DESKTOP: "KDE"
`
	kde, err := ParsePluginYAML(kdeYAML)
	if err != nil {
		t.Fatalf("ParsePluginYAML(kdeneon) failed: %v", err)
	}
	if kde.ID != "kdeneon" || kde.Icon != "monitor" || kde.Order != 20 || kde.Resources.PIDsLimit != 4096 {
		t.Fatalf("unexpected kdeneon parsed struct: %+v", kde)
	}
	if !reflect.DeepEqual(kde.Devices, []string{"/dev/dri"}) {
		t.Fatalf("unexpected kdeneon devices: %v", kde.Devices)
	}
	if kde.Env["XDG_SESSION_TYPE"] != "wayland" || kde.Env["XDG_CURRENT_DESKTOP"] != "KDE" {
		t.Fatalf("unexpected kdeneon env: %v", kde.Env)
	}
}

func TestParsePluginYAML_Validation(t *testing.T) {
	for _, bad := range []string{
		`id: "host"` + "\n" + `image: "ubuntu:24.04"`,
		`id: "../escape"` + "\n" + `image: "ubuntu:24.04"`,
		`id: ""` + "\n" + `image: "ubuntu:24.04"`,
		`id: "valid"` + "\n" + `image: ""`,
	} {
		if _, err := ParsePluginYAML(bad); err == nil {
			t.Fatalf("expected ParsePluginYAML to reject:\n%s", bad)
		}
	}
}

func TestNewPluginRegistry_DiscoverySortingFilteringAndFallback(t *testing.T) {
	// 1. Empty directory -> synthesized fallback "sandbox" plugin with custom image
	emptyDir := t.TempDir()
	fbReg := NewPluginRegistry(emptyDir, "", "custom-sandbox:v2")
	fbList := fbReg.List()
	if len(fbList) != 1 || fbList[0].ID != "sandbox" || fbList[0].Image != "custom-sandbox:v2" {
		t.Fatalf("expected synthesized sandbox fallback with custom-sandbox:v2, got %+v", fbList)
	}
	if fbList[0].Resources.Memory != "2g" || fbList[0].Resources.CPUs != "2" || fbList[0].Resources.PIDsLimit != 512 || fbList[0].Resources.ShmSize != "256m" {
		t.Fatalf("unexpected synthesized fallback resources: %+v", fbList[0].Resources)
	}

	// 2. Multi-plugin discovery, order sorting, disabled filtering, and EnabledPlugins allowlist
	pluginsRoot := t.TempDir()
	writePlugin := func(subdir, content string) {
		dir := filepath.Join(pluginsRoot, subdir)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	writePlugin("container-kdeneon", `
id: "kdeneon"
name: "KDE Neon Desktop"
icon: "monitor"
order: 20
enabled: true
image: "gotty-kdeneon:latest"
`)
	writePlugin("container-sandbox", `
id: "sandbox"
name: "Sandbox Shell"
icon: "box"
order: 10
enabled: true
image: "gotty-sandbox:latest"
`)
	writePlugin("container-disabled", `
id: "disabled-env"
name: "Disabled Env"
order: 1
enabled: false
image: "ubuntu:24.04"
`)
	writePlugin("container-tie", `
id: "alpha"
name: "Alpha CLI"
order: 10
enabled: true
image: "alpine:latest"
`)

	reg := NewPluginRegistry(pluginsRoot, "", "")
	got := reg.List()
	if len(got) != 3 {
		t.Fatalf("expected 3 enabled plugins, got %d: %+v", len(got), got)
	}
	// Order 10 tie broken alphabetically ("alpha" then "sandbox"), followed by order 20 ("kdeneon")
	if got[0].ID != "alpha" || got[1].ID != "sandbox" || got[2].ID != "kdeneon" {
		t.Fatalf("unexpected plugin sort order: %s, %s, %s", got[0].ID, got[1].ID, got[2].ID)
	}

	// Filter via EnabledPlugins comma list
	filtered := NewPluginRegistry(pluginsRoot, "kdeneon, sandbox", "")
	fList := filtered.List()
	if len(fList) != 2 || fList[0].ID != "sandbox" || fList[1].ID != "kdeneon" {
		t.Fatalf("unexpected filtered plugins: %+v", fList)
	}

	// 3. Default discovery from ./plugins in working directory when PluginsDir == ""
	wdTmp := t.TempDir()
	wdPluginDir := filepath.Join(wdTmp, "plugins", "container-custom")
	if err := os.MkdirAll(wdPluginDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wdPluginDir, "plugin.yaml"), []byte("id: \"custom\"\nname: \"Custom\"\norder: 5\nenabled: true\nimage: \"ubuntu:24.04\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wdTmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	wdReg := NewPluginRegistry("", "", "")
	if p, ok := wdReg.Get("custom"); !ok || p.Image != "ubuntu:24.04" {
		t.Fatalf("expected default discovery to load ./plugins/container-custom/plugin.yaml, got %+v", wdReg.List())
	}
}
