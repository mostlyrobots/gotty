package server

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sorenisanerd/gotty/pkg/auth"
)

func TestBuildPluginRunAndExecArgs_MountDeviceFilteringAndPodmanPasswd(t *testing.T) {
	user := &auth.UserIdentity{
		Username: "lcoady",
		UID:      1000,
		GID:      1000,
		HomeDir:  "/home/lcoady",
		Shell:    "/bin/bash",
	}
	plugin := ContainerPlugin{
		ID:    "kdeneon",
		Name:  "KDE Neon Desktop",
		Image: "gotty-kdeneon:latest",
		Shell: "/bin/bash",
		Resources: PluginResources{
			Memory:    "8g",
			CPUs:      "4",
			PIDsLimit: 4096,
			ShmSize:   "2g",
		},
		Devices: []string{"/dev/dri", "/dev/nonexistent-gpu"},
		Mounts: []string{
			"/usr/local/bin/godl:/usr/local/bin/godl:ro",
			"/missing/host/bin:/usr/local/bin/missing:ro",
		},
		Env: map[string]string{
			"XDG_SESSION_TYPE":    "wayland",
			"XDG_CURRENT_DESKTOP": "KDE",
		},
	}

	existing := map[string]bool{
		"/dev/dri":            true,
		"/usr/local/bin/godl": true,
	}
	existsFn := func(p string) bool { return existing[p] }

	containerName := ContainerName(plugin.ID, user.Username)
	if containerName != "gotty-kdeneon-lcoady" {
		t.Fatalf("got containerName %q, want gotty-kdeneon-lcoady", containerName)
	}

	podmanArgs := BuildPluginRunArgsWithCheck("podman", user, containerName, plugin, existsFn)
	joinedPodman := strings.Join(podmanArgs, " ")

	for _, want := range []string{
		"run -d --init --name gotty-kdeneon-lcoady",
		"--memory=8g",
		"--cpus=4",
		"--pids-limit=4096",
		"--shm-size=2g",
		"--cap-drop=MKNOD",
		"--cap-drop=SYS_ADMIN",
		"--cap-drop=NET_ADMIN",
		"--security-opt label=disable",
		"--tmpfs /tmp:rw,exec,nosuid,nodev,mode=1777",
		"--passwd-entry=lcoady:x:1000:1000:lcoady:/home/lcoady:/bin/bash",
		"-u 1000:1000",
		"-v /home/lcoady:/home/lcoady",
		"-v /usr/local/bin/godl:/usr/local/bin/godl:ro",
		"--device /dev/dri",
		"-w /home/lcoady",
		"-e HOME=/home/lcoady",
		"-e USER=lcoady",
		"-e GOTTY_USER=lcoady",
		"-e TERM=xterm-256color",
		"-e XDG_CURRENT_DESKTOP=KDE",
		"-e XDG_SESSION_TYPE=wayland",
		"gotty-kdeneon:latest sleep infinity",
	} {
		if !strings.Contains(joinedPodman, want) {
			t.Errorf("podman run args missing %q:\n%s", want, joinedPodman)
		}
	}

	for _, unwanted := range []string{"/dev/nonexistent-gpu", "/missing/host/bin"} {
		if strings.Contains(joinedPodman, unwanted) {
			t.Errorf("podman run args should have skipped missing path %q:\n%s", unwanted, joinedPodman)
		}
	}

	dockerArgs := strings.Join(BuildPluginRunArgsWithCheck("docker", user, containerName, plugin, existsFn), " ")
	if strings.Contains(dockerArgs, "--passwd-entry=") {
		t.Errorf("docker run args should not include podman --passwd-entry:\n%s", dockerArgs)
	}

	execArgs := strings.Join(BuildPluginExecArgs(user, containerName, plugin), " ")
	wantExec := "exec -it -u 1000:1000 -w /home/lcoady -e HOME=/home/lcoady -e USER=lcoady -e LOGNAME=lcoady -e TERM=xterm-256color gotty-kdeneon-lcoady /bin/bash -l"
	if execArgs != wantExec {
		t.Fatalf("exec args mismatch:\ngot:  %s\nwant: %s", execArgs, wantExec)
	}
}

// writeMockRuntime creates a fake podman script that tracks container state on disk in stateDir
// and logs every invocation to stateDir/calls.log.
func writeMockRuntime(t *testing.T, stateDir string) string {
	t.Helper()
	scriptPath := filepath.Join(stateDir, "podman")
	script := `#!/usr/bin/env bash
set -euo pipefail
STATE_DIR="` + stateDir + `"
echo "$*" >> "$STATE_DIR/calls.log"

subcmd="${1:-}"
shift || true

case "$subcmd" in
  inspect)
    fmt=""
    name=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "--format" ]; then
        fmt="$2"
        shift 2
      else
        name="$1"
        shift
      fi
    done
    if [ -f "$STATE_DIR/running-$name" ]; then
      if [ "$fmt" = "{{.State.Running}}" ]; then
        echo "true"
        exit 0
      elif [ "$fmt" = "{{.State.Pid}}" ]; then
        cat "$STATE_DIR/running-$name"
        exit 0
      fi
    fi
    echo "Error: no such container $name" >&2
    exit 1
    ;;
  rm)
    name=""
    while [ $# -gt 0 ]; do
      case "$1" in
        -f) shift ;;
        -t) shift 2 ;;
        *) name="$1"; shift ;;
      esac
    done
    if [ -n "$name" ]; then
      rm -f "$STATE_DIR/running-$name"
    fi
    exit 0
    ;;
  run)
    name=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "--name" ]; then
        name="$2"
        shift 2
      else
        shift
      fi
    done
    echo "$$" > "$STATE_DIR/running-$name"
    echo "cid-$name"
    exit 0
    ;;
  exec)
    workdir=""
    while [ $# -gt 0 ]; do
      case "$1" in
        -it) shift ;;
        -u|-e) shift 2 ;;
        -w) workdir="$2"; shift 2 ;;
        gotty-*) shift; break ;;
        *) shift ;;
      esac
    done
    if [ -n "$workdir" ] && [ -d "$workdir" ]; then
      cd "$workdir"
    fi
    # Run an interactive cat/sh loop that exits cleanly on SIGHUP/SIGTERM
    exec /bin/sh -c 'trap "exit 0" HUP TERM INT; echo "READY"; while IFS= read -r line; do echo "ECHO:$line"; done'
    ;;
  *)
    exit 1
    ;;
esac
`
	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		t.Fatalf("failed to write mock podman script: %v", err)
	}
	return scriptPath
}

func TestContainerManager_SingletonLifecycleExecCloseAndStop(t *testing.T) {
	stateDir := t.TempDir()
	homeDir := filepath.Join(stateDir, "home", "alice")
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		t.Fatal(err)
	}
	mockPodman := writeMockRuntime(t, stateDir)

	reg := NewPluginRegistryFromSlice([]ContainerPlugin{
		SynthesizedSandboxPlugin("gotty-sandbox:latest"),
		{
			ID:          "kdeneon",
			Name:        "KDE Neon Desktop",
			Description: "Plasma 6 Wayland",
			Icon:        "monitor",
			Order:       20,
			Enabled:     true,
			Image:       "gotty-kdeneon:latest",
			Shell:       "/bin/bash",
		},
	}, "")

	cm := NewContainerManager(mockPodman, reg, false)
	user := &auth.UserIdentity{
		Username:     "alice",
		UID:          1000,
		GID:          1000,
		HomeDir:      homeDir,
		Shell:        "/bin/bash",
		IsHostAccess: false,
	}

	// 1. Concurrent EnsureContainerRunning calls must start gotty-sandbox-alice only ONCE
	sandboxPlugin, _ := reg.Get("sandbox")
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := cm.EnsureContainerRunning(user, sandboxPlugin)
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("EnsureContainerRunning error: %v", err)
	}

	callsBytes, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	runCount := 0
	for _, line := range strings.Split(string(callsBytes), "\n") {
		if strings.HasPrefix(line, "run -d --init --name gotty-sandbox-alice") {
			runCount++
		}
	}
	if runCount != 1 {
		t.Fatalf("expected exactly 1 'podman run' across 4 concurrent calls, got %d:\n%s", runCount, string(callsBytes))
	}

	// 2. Spawn two tabs via SpawnSlave; closing Tab 1 MUST NOT stop gotty-sandbox-alice
	tab1, err := cm.SpawnSlave(user, "sess-1", "sandbox")
	if err != nil {
		t.Fatalf("SpawnSlave tab1 failed: %v", err)
	}
	tab2, err := cm.SpawnSlave(user, "sess-2", "sandbox")
	if err != nil {
		t.Fatalf("SpawnSlave tab2 failed: %v", err)
	}

	buf := make([]byte, 128)
	n, err := tab1.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "READY") {
		t.Fatalf("tab1 initial PTY read failed: %q (%v)", string(buf[:n]), err)
	}

	// ResolveCWD on tab1 should resolve homeDir cleanly
	if cwd, err := tab1.ResolveCWD(); err != nil || cwd != homeDir {
		t.Fatalf("tab1 ResolveCWD got %q (err=%v), want %q", cwd, err, homeDir)
	}

	// Close Tab 1: must kill only exec process, leaving container running
	tab1.closeTimeout = 500 * time.Millisecond
	if err := tab1.Close(); err != nil {
		t.Fatalf("tab1.Close() failed: %v", err)
	}

	statuses := cm.ListUserContainers(user)
	if len(statuses) != 2 {
		t.Fatalf("expected 2 plugin statuses, got %+v", statuses)
	}
	if statuses[0].ID != "sandbox" || !statuses[0].Running {
		t.Fatalf("expected sandbox container to STILL be running after closing Tab 1, got %+v", statuses[0])
	}
	if statuses[1].ID != "kdeneon" || statuses[1].Running {
		t.Fatalf("expected kdeneon container to be stopped, got %+v", statuses[1])
	}

	// Tab 2 remains alive and responsive
	_, _ = tab2.Write([]byte("ping\n"))
	deadline := time.Now().Add(2 * time.Second)
	var tab2Out strings.Builder
	for time.Now().Before(deadline) {
		n2, rErr := tab2.Read(buf)
		if n2 > 0 {
			tab2Out.Write(buf[:n2])
			if strings.Contains(tab2Out.String(), "ECHO:ping") {
				break
			}
		}
		if rErr != nil {
			break
		}
	}
	if !strings.Contains(tab2Out.String(), "ECHO:ping") {
		t.Fatalf("expected tab2 PTY to echo ping while container remains alive, got %q", tab2Out.String())
	}
	tab2.closeTimeout = 500 * time.Millisecond
	_ = tab2.Close()

	// Verify zero `stop` invocations were issued by ContainerSlave.Close()
	callsAfterClose, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	for _, line := range strings.Split(string(callsAfterClose), "\n") {
		if strings.HasPrefix(line, "stop ") {
			t.Fatalf("ContainerSlave.Close() must not stop the singleton container, saw: %s", line)
		}
	}

	// 3. Explicit StopUserContainer removes gotty-sandbox-alice via `rm -f -t 3`
	if err := cm.StopUserContainer(user, "sandbox"); err != nil {
		t.Fatalf("StopUserContainer failed: %v", err)
	}
	statusesAfterStop := cm.ListUserContainers(user)
	if statusesAfterStop[0].Running {
		t.Fatalf("expected sandbox container to be stopped after StopUserContainer, got %+v", statusesAfterStop[0])
	}
	callsFinal, _ := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	if !strings.Contains(string(callsFinal), "rm -f -t 3 gotty-sandbox-alice") {
		t.Fatalf("expected 'rm -f -t 3 gotty-sandbox-alice' in runtime calls:\n%s", string(callsFinal))
	}
}
