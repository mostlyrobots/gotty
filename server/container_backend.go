package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/pkg/errors"

	"github.com/sorenisanerd/gotty/pkg/auth"
)

// ErrPluginNotFound is returned when an operation references an unknown or disabled plugin ID.
var ErrPluginNotFound = errors.New("container plugin not found")

// CWDResolver is an optional interface implemented by Slave backends that can
// report the active working directory of the running shell process.
type CWDResolver interface {
	ResolveCWD() (string, error)
}

// ContainerPIDResolver is an optional interface implemented by Slave backends that run
// inside an isolated container network namespace and can report the container's init PID on the host.
type ContainerPIDResolver interface {
	IsSandboxedContainer() bool
	ResolveContainerPID() (int, error)
}

// PluginContainerStatus represents the UI metadata and live running status of a container plugin for a user.
type PluginContainerStatus struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Running     bool   `json:"running"`
}

// ContainerOptions configures spawning a ContainerSlave session.
type ContainerOptions struct {
	Runtime      string            // "docker" or "podman" (auto-detected if empty)
	DefaultImage string            // e.g., "gotty-sandbox:latest"
	Mode         string            // "host" or registered plugin ID
	FallbackHost bool              // Fallback to local shell if container runtime is unavailable
	Registry     *PluginRegistry   // Optional plugin registry
	Manager      *ContainerManager // Optional shared singleton ContainerManager
}

// ContainerName returns the deterministic singleton container name gotty-<plugin_id>-<username>.
func ContainerName(pluginID string, username string) string {
	return fmt.Sprintf("gotty-%s-%s", sanitizeContainerToken(pluginID), sanitizeContainerToken(username))
}

func sanitizeContainerToken(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '.' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// DetectContainerRuntime returns configured if non-empty, or auto-detects podman or docker in PATH.
func DetectContainerRuntime(configured string) string {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		return trimmed
	}
	if _, err := exec.LookPath("podman"); err == nil {
		return "podman"
	}
	if _, err := exec.LookPath("docker"); err == nil {
		return "docker"
	}
	return ""
}

func isPodmanRuntime(runtime string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(runtime)))
	return strings.Contains(base, "podman")
}

// BuildPluginRunArgs constructs the CLI arguments for starting a persistent singleton plugin container:
// <runtime> run -d --init --name gotty-<id>-<user> ... <plugin.Image> sleep infinity
func BuildPluginRunArgs(runtime string, user *auth.UserIdentity, containerName string, plugin ContainerPlugin) []string {
	return BuildPluginRunArgsWithCheck(runtime, user, containerName, plugin, fileExists)
}

// BuildPluginRunArgsWithCheck constructs singleton container `run -d --init` arguments using existsFn
// to filter optional host mounts and devices.
func BuildPluginRunArgsWithCheck(runtime string, user *auth.UserIdentity, containerName string, plugin ContainerPlugin, existsFn func(string) bool) []string {
	if existsFn == nil {
		existsFn = fileExists
	}
	image := strings.TrimSpace(plugin.Image)
	if image == "" {
		image = "gotty-sandbox:latest"
	}
	shell := strings.TrimSpace(plugin.Shell)
	if shell == "" {
		shell = strings.TrimSpace(user.Shell)
	}
	if shell == "" {
		shell = "/bin/bash"
	}
	homeDir := user.HomeDir
	if homeDir == "" {
		homeDir = filepath.Join("/home", user.Username)
	}

	args := []string{
		"run", "-d", "--init",
		"--name", containerName,
	}

	if mem := strings.TrimSpace(plugin.Resources.Memory); mem != "" {
		args = append(args, "--memory="+mem)
	}
	if cpus := strings.TrimSpace(plugin.Resources.CPUs); cpus != "" {
		args = append(args, "--cpus="+cpus)
	}
	if plugin.Resources.PIDsLimit > 0 {
		args = append(args, fmt.Sprintf("--pids-limit=%d", plugin.Resources.PIDsLimit))
	}
	if shm := strings.TrimSpace(plugin.Resources.ShmSize); shm != "" {
		args = append(args, "--shm-size="+shm)
	}

	args = append(args,
		"--cap-drop=MKNOD",
		"--cap-drop=SYS_ADMIN",
		"--cap-drop=SYS_MODULE",
		"--cap-drop=SYS_PTRACE",
		"--cap-drop=SYS_RAWIO",
		"--cap-drop=NET_ADMIN",
		"--cap-drop=MAC_ADMIN",
		"--cap-drop=MAC_OVERRIDE",
		"--security-opt", "label=disable",
		"--tmpfs", "/tmp:rw,exec,nosuid,nodev,mode=1777",
	)

	if isPodmanRuntime(runtime) {
		passwdEntry := fmt.Sprintf("%s:x:%d:%d:%s:%s:%s", user.Username, user.UID, user.GID, user.Username, homeDir, shell)
		args = append(args, "--passwd-entry="+passwdEntry)
	}

	args = append(args,
		"-u", fmt.Sprintf("%d:%d", user.UID, user.GID),
		"-v", fmt.Sprintf("%s:%s", homeDir, homeDir),
	)

	for _, mountSpec := range plugin.Mounts {
		spec := strings.TrimSpace(mountSpec)
		if spec == "" {
			continue
		}
		src := strings.SplitN(spec, ":", 2)[0]
		if src != "" && existsFn(src) {
			args = append(args, "-v", spec)
		}
	}

	for _, devSpec := range plugin.Devices {
		spec := strings.TrimSpace(devSpec)
		if spec == "" {
			continue
		}
		src := strings.SplitN(spec, ":", 2)[0]
		if src != "" && existsFn(src) {
			args = append(args, "--device", spec)
		}
	}

	args = append(args,
		"-w", homeDir,
		"-e", "HOME="+homeDir,
		"-e", "USER="+user.Username,
		"-e", "GOTTY_USER="+user.Username,
		"-e", "TERM=xterm-256color",
	)

	if len(plugin.Env) > 0 {
		keys := make([]string, 0, len(plugin.Env))
		for k := range plugin.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "-e", k+"="+plugin.Env[k])
		}
	}

	args = append(args, image, "sleep", "infinity")
	return args
}

// BuildPluginExecArgs constructs the CLI arguments for attaching an interactive login shell tab
// to a running singleton plugin container:
// <runtime> exec -it -u <uid>:<gid> -w <home> -e HOME=<home> -e USER=<user> -e LOGNAME=<user> -e TERM=xterm-256color <name> <shell> -l
func BuildPluginExecArgs(user *auth.UserIdentity, containerName string, plugin ContainerPlugin) []string {
	shell := strings.TrimSpace(plugin.Shell)
	if shell == "" {
		shell = strings.TrimSpace(user.Shell)
	}
	if shell == "" || shell == "/bin/sh" {
		if strings.Contains(plugin.Image, "sandbox") || strings.Contains(plugin.Image, "kdeneon") || strings.Contains(plugin.Image, "gotty") {
			shell = "/bin/bash"
		} else if shell == "" {
			shell = "/bin/bash"
		}
	}
	homeDir := user.HomeDir
	if homeDir == "" {
		homeDir = filepath.Join("/home", user.Username)
	}

	return []string{
		"exec", "-it",
		"-u", fmt.Sprintf("%d:%d", user.UID, user.GID),
		"-w", homeDir,
		"-e", "HOME=" + homeDir,
		"-e", "USER=" + user.Username,
		"-e", "LOGNAME=" + user.Username,
		"-e", "TERM=xterm-256color",
		containerName,
		shell, "-l",
	}
}

// BuildContainerArgs constructs sandboxed container run arguments using the default sandbox plugin profile.
func BuildContainerArgs(user *auth.UserIdentity, containerName string, image string, shell string) []string {
	plugin := SynthesizedSandboxPlugin(image)
	if strings.TrimSpace(shell) != "" {
		plugin.Shell = strings.TrimSpace(shell)
	}
	plugin.Devices = []string{"/dev/dri"}
	return BuildPluginRunArgs("", user, containerName, plugin)
}

// ContainerManager coordinates singleton container lifecycle per (username, plugin.ID).
type ContainerManager struct {
	runtime      string
	registry     *PluginRegistry
	fallbackHost bool
	pathExists   func(string) bool

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex
}

// NewContainerManager creates a ContainerManager for the given runtime and PluginRegistry.
func NewContainerManager(configuredRuntime string, registry *PluginRegistry, fallbackHost bool) *ContainerManager {
	if registry == nil {
		registry = NewPluginRegistryFromSlice(nil, "")
	}
	rt := DetectContainerRuntime(configuredRuntime)
	return &ContainerManager{
		runtime:      rt,
		registry:     registry,
		fallbackHost: fallbackHost,
		pathExists:   fileExists,
		locks:        make(map[string]*sync.Mutex),
	}
}

// Runtime returns the active container engine binary ("podman", "docker", or "").
func (cm *ContainerManager) Runtime() string {
	if cm == nil {
		return ""
	}
	return cm.runtime
}

// Registry returns the PluginRegistry associated with this ContainerManager.
func (cm *ContainerManager) Registry() *PluginRegistry {
	if cm == nil {
		return NewPluginRegistryFromSlice(nil, "")
	}
	return cm.registry
}

func (cm *ContainerManager) lockFor(username, pluginID string) *sync.Mutex {
	key := username + "\x00" + strings.ToLower(strings.TrimSpace(pluginID))
	cm.locksMu.Lock()
	defer cm.locksMu.Unlock()
	mu, ok := cm.locks[key]
	if !ok {
		mu = &sync.Mutex{}
		cm.locks[key] = mu
	}
	return mu
}

func isRunningOutput(out []byte) bool {
	val := strings.Trim(strings.TrimSpace(string(out)), "'\"")
	return strings.EqualFold(val, "true")
}

func (cm *ContainerManager) inspectRunning(ctx context.Context, containerName string) bool {
	if cm == nil || cm.runtime == "" || containerName == "" {
		return false
	}
	out, err := exec.CommandContext(ctx, cm.runtime, "inspect", "--format", "{{.State.Running}}", containerName).Output()
	if err != nil {
		return false
	}
	return isRunningOutput(out)
}

// EnsureContainerRunning guarantees that gotty-<plugin.ID>-<user.Username> is running in the background.
// Guarded by a per-(username, plugin.ID) mutex so concurrent tab creations never race.
func (cm *ContainerManager) EnsureContainerRunning(user *auth.UserIdentity, plugin ContainerPlugin) (string, error) {
	if user == nil || user.Username == "" {
		return "", errors.New("container_backend: valid user identity is required")
	}
	if cm.runtime == "" {
		return "", errors.New("container_backend: no container runtime available")
	}

	mu := cm.lockFor(user.Username, plugin.ID)
	mu.Lock()
	defer mu.Unlock()

	containerName := ContainerName(plugin.ID, user.Username)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if cm.inspectRunning(ctx, containerName) {
		return containerName, nil
	}

	// Clean up any stopped/exited/created container remnant before starting fresh
	_ = exec.Command(cm.runtime, "rm", "-f", containerName).Run()

	runArgs := BuildPluginRunArgsWithCheck(cm.runtime, user, containerName, plugin, cm.pathExists)
	out, err := exec.Command(cm.runtime, runArgs...).CombinedOutput()
	if err != nil {
		return "", errors.Wrapf(err, "failed to start container %s: %s", containerName, strings.TrimSpace(string(out)))
	}

	return containerName, nil
}

// ListUserContainers concurrently inspects the running state of all enabled plugins for user.
func (cm *ContainerManager) ListUserContainers(user *auth.UserIdentity) []PluginContainerStatus {
	plugins := cm.Registry().List()
	statuses := make([]PluginContainerStatus, len(plugins))
	for i, p := range plugins {
		statuses[i] = PluginContainerStatus{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
			Icon:        p.Icon,
			Running:     false,
		}
	}

	if user == nil || user.Username == "" || cm == nil || cm.runtime == "" || len(plugins) == 0 {
		return statuses
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for i, p := range plugins {
		wg.Add(1)
		go func(idx int, plug ContainerPlugin) {
			defer wg.Done()
			name := ContainerName(plug.ID, user.Username)
			statuses[idx].Running = cm.inspectRunning(ctx, name)
		}(i, p)
	}
	wg.Wait()

	return statuses
}

// StopUserContainer stops and removes the singleton container gotty-<pluginID>-<username>.
func (cm *ContainerManager) StopUserContainer(user *auth.UserIdentity, pluginID string) error {
	if user == nil || user.Username == "" {
		return errors.New("container_backend: valid user identity is required")
	}
	plugin, ok := cm.Registry().Get(pluginID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrPluginNotFound, pluginID)
	}
	if cm == nil || cm.runtime == "" {
		return nil
	}

	mu := cm.lockFor(user.Username, plugin.ID)
	mu.Lock()
	defer mu.Unlock()

	containerName := ContainerName(plugin.ID, user.Username)
	out, err := exec.Command(cm.runtime, "rm", "-f", "-t", "3", containerName).CombinedOutput()
	if err != nil {
		msg := strings.ToLower(strings.TrimSpace(string(out)))
		if strings.Contains(msg, "no such container") || strings.Contains(msg, "not found") {
			return nil
		}
		// Fallback for Docker versions whose `rm` subcommand does not accept `-t`
		if strings.Contains(msg, "unknown shorthand flag") || strings.Contains(msg, "flag provided but not defined") {
			_ = exec.Command(cm.runtime, "stop", "-t", "3", containerName).Run()
			out2, err2 := exec.Command(cm.runtime, "rm", "-f", containerName).CombinedOutput()
			if err2 == nil {
				return nil
			}
			msg2 := strings.ToLower(strings.TrimSpace(string(out2)))
			if strings.Contains(msg2, "no such container") || strings.Contains(msg2, "not found") {
				return nil
			}
			return errors.Wrapf(err2, "failed to stop container %s: %s", containerName, strings.TrimSpace(string(out2)))
		}
		return errors.Wrapf(err, "failed to stop container %s: %s", containerName, strings.TrimSpace(string(out)))
	}
	return nil
}

// ContainerSlave manages an interactive PTY connected to a container `exec` shell (or direct host shell).
type ContainerSlave struct {
	user          *auth.UserIdentity
	containerName string
	pluginID      string
	runtime       string
	isDirectHost  bool
	cmd           *exec.Cmd
	ptyFile       *os.File
	ptyClosed     chan struct{}
	closeTimeout  time.Duration
}

// SpawnSlave ensures the target plugin container is running and attaches a new `exec -it` PTY tab
// (or spawns a direct host PTY when mode == "host" and user.IsHostAccess is true).
func (cm *ContainerManager) SpawnSlave(user *auth.UserIdentity, sessionID string, mode string) (*ContainerSlave, error) {
	if user == nil {
		return nil, errors.New("container_backend: nil user identity")
	}

	reg := cm.Registry()
	normalizedMode := normalizeSessionMode(user, mode, reg)

	var cmd *exec.Cmd
	var isDirectHost bool
	var containerName string
	var pluginID string

	if normalizedMode != "host" && cm.runtime != "" && !cm.fallbackHost {
		plugin, ok := reg.Get(normalizedMode)
		if !ok {
			plugin = reg.DefaultPlugin()
		}
		pluginID = plugin.ID
		var err error
		containerName, err = cm.EnsureContainerRunning(user, plugin)
		if err != nil {
			return nil, err
		}
		execArgs := BuildPluginExecArgs(user, containerName, plugin)
		cmd = exec.Command(cm.runtime, execArgs...)
	} else {
		isDirectHost = true
		shell := user.Shell
		if shell == "" || !fileExists(shell) {
			if fileExists("/bin/bash") {
				shell = "/bin/bash"
			} else {
				shell = "/bin/sh"
			}
		}
		cmd = exec.Command(shell)
		if user.HomeDir != "" && fileExists(user.HomeDir) {
			cmd.Dir = user.HomeDir
		}
		var cleanEnv []string
		for _, kv := range []string{"LANG", "LC_ALL", "TZ", "COLORTERM"} {
			if val := os.Getenv(kv); val != "" {
				cleanEnv = append(cleanEnv, kv+"="+val)
			}
		}
		cmd.Env = append(cleanEnv,
			"TERM=xterm-256color",
			"GOTTY_USER="+user.Username,
			"GOTTY_SESSION_ID="+sessionID,
			"GOTTY_MODE="+normalizedMode,
			"USER="+user.Username,
			"LOGNAME="+user.Username,
			"SHELL="+shell,
			"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		)
		if user.HomeDir != "" {
			cmd.Env = append(cmd.Env, "HOME="+user.HomeDir)
		}

		xdgRuntimeDir := fmt.Sprintf("/run/user/%d", user.UID)
		if fileExists(xdgRuntimeDir) {
			cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+xdgRuntimeDir)
			dbusBus := filepath.Join(xdgRuntimeDir, "bus")
			if fileExists(dbusBus) {
				cmd.Env = append(cmd.Env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+dbusBus)
			}
		}
		if user.UID > 0 && os.Geteuid() == 0 {
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Credential: &syscall.Credential{
					Uid:    user.UID,
					Gid:    user.GID,
					Groups: user.GroupIDs,
				},
			}
		}
	}

	ptyFile, err := pty.Start(cmd)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to start PTY session for %s", user.Username)
	}

	ptyClosed := make(chan struct{})
	cs := &ContainerSlave{
		user:          user,
		containerName: containerName,
		pluginID:      pluginID,
		runtime:       cm.runtime,
		isDirectHost:  isDirectHost,
		cmd:           cmd,
		ptyFile:       ptyFile,
		ptyClosed:     ptyClosed,
		closeTimeout:  3 * time.Second,
	}

	go func() {
		defer func() {
			_ = cs.ptyFile.Close()
			close(cs.ptyClosed)
		}()
		_ = cs.cmd.Wait()
	}()

	return cs, nil
}

// NewContainerSlave spawns a container `exec` PTY (ensuring the singleton container is running)
// or a direct host shell PTY for the given UserIdentity.
func NewContainerSlave(user *auth.UserIdentity, sessionID string, opts ContainerOptions) (*ContainerSlave, error) {
	mgr := opts.Manager
	if mgr == nil {
		reg := opts.Registry
		if reg == nil {
			reg = NewPluginRegistryFromSlice([]ContainerPlugin{SynthesizedSandboxPlugin(opts.DefaultImage)}, opts.DefaultImage)
		}
		mgr = NewContainerManager(opts.Runtime, reg, opts.FallbackHost)
	}
	return mgr.SpawnSlave(user, sessionID, opts.Mode)
}

func (cs *ContainerSlave) Read(p []byte) (int, error) {
	return cs.ptyFile.Read(p)
}

func (cs *ContainerSlave) Write(p []byte) (int, error) {
	return cs.ptyFile.Write(p)
}

// Close terminates ONLY this tab's `exec` (or host shell) process via SIGHUP then SIGKILL after 3s.
// It NEVER stops the persistent singleton container gotty-<id>-<user>.
func (cs *ContainerSlave) Close() error {
	if cs.cmd != nil && cs.cmd.Process != nil {
		_ = cs.cmd.Process.Signal(syscall.SIGHUP)
	}
	timeout := cs.closeTimeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	select {
	case <-cs.ptyClosed:
		return nil
	case <-time.After(timeout):
		if cs.cmd != nil && cs.cmd.Process != nil {
			_ = cs.cmd.Process.Signal(syscall.SIGKILL)
		}
		return nil
	}
}

func (cs *ContainerSlave) WindowTitleVariables() map[string]interface{} {
	pid := 0
	if cs.cmd != nil && cs.cmd.Process != nil {
		pid = cs.cmd.Process.Pid
	}
	return map[string]interface{}{
		"command":  cs.user.Shell,
		"username": cs.user.Username,
		"pid":      pid,
	}
}

func (cs *ContainerSlave) ResizeTerminal(width int, height int) error {
	window := pty.Winsize{
		Rows: uint16(height),
		Cols: uint16(width),
	}
	return pty.Setsize(cs.ptyFile, &window)
}

// IsSandboxedContainer returns true if this slave is attached to a container rather than directly on the host.
func (cs *ContainerSlave) IsSandboxedContainer() bool {
	return !cs.isDirectHost && cs.runtime != "" && cs.containerName != ""
}

// ResolveContainerPID returns the host PID of the container's init process via docker/podman inspect.
func (cs *ContainerSlave) ResolveContainerPID() (int, error) {
	if !cs.IsSandboxedContainer() {
		return 0, errors.New("session is not running in a container")
	}
	out, err := exec.Command(cs.runtime, "inspect", "--format", "{{.State.Pid}}", cs.containerName).Output()
	if err != nil {
		return 0, errors.Wrap(err, "failed to inspect container PID")
	}
	pidStr := strings.Trim(strings.TrimSpace(string(out)), "'\"")
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 0 {
		return 0, errors.New("invalid container PID")
	}
	return pid, nil
}

// ResolveCWD resolves the active working directory of this tab's shell process via /proc.
func (cs *ContainerSlave) ResolveCWD() (string, error) {
	if cs.isDirectHost {
		if cs.cmd != nil && cs.cmd.Process != nil && cs.cmd.Process.Pid > 0 {
			if cwd, err := resolveProcCWD(cs.cmd.Process.Pid); err == nil {
				return cwd, nil
			}
		}
		return "", errors.New("unable to resolve host process CWD")
	}

	var containerPID int
	if pid, err := cs.ResolveContainerPID(); err == nil && pid > 0 {
		containerPID = pid
	}

	// 1. Check direct descendants of this tab's `exec` client process (e.g. podman -> crun -> bash -l -> subshell)
	if cs.cmd != nil && cs.cmd.Process != nil && cs.cmd.Process.Pid > 0 {
		if cwd, ok := resolveExecDescendantCWD(cs.cmd.Process.Pid, containerPID); ok {
			return cwd, nil
		}
	}

	// 2. Check active shell processes inside the container's mount namespace (e.g. docker/containerd-shim exec)
	if containerPID > 0 {
		if cwd, ok := resolveContainerNamespaceShellCWD(containerPID); ok {
			return cwd, nil
		}
		// 3. Fallback to container init process CWD (-w <home>)
		if cwd, err := resolveProcCWD(containerPID); err == nil {
			return cwd, nil
		}
	}

	// 4. Final fallback to cmd PID if readable
	if cs.cmd != nil && cs.cmd.Process != nil && cs.cmd.Process.Pid > 0 {
		if cwd, err := resolveProcCWD(cs.cmd.Process.Pid); err == nil {
			return cwd, nil
		}
	}

	return "", errors.New("unable to resolve process CWD")
}

func readProcChildren(pid int) []int {
	childrenPath := fmt.Sprintf("/proc/%d/task/%d/children", pid, pid)
	data, err := os.ReadFile(childrenPath)
	if err != nil {
		return nil
	}
	var pids []int
	for _, field := range strings.Fields(string(data)) {
		if childPid, err := strconv.Atoi(field); err == nil && childPid > 0 {
			pids = append(pids, childPid)
		}
	}
	return pids
}

func deepestChildPID(pid int, maxDepth int) int {
	curr := pid
	for depth := 0; depth < maxDepth; depth++ {
		children := readProcChildren(curr)
		if len(children) == 0 {
			break
		}
		curr = children[len(children)-1]
	}
	return curr
}

func resolveExecDescendantCWD(execPID int, containerPID int) (string, bool) {
	var targetMntNS string
	if containerPID > 0 {
		targetMntNS, _ = os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", containerPID))
	}

	// BFS/DFS over descendants of execPID
	queue := readProcChildren(execPID)
	visited := map[int]bool{execPID: true}
	var candidate int

	for len(queue) > 0 && len(visited) < 64 {
		pid := queue[0]
		queue = queue[1:]
		if visited[pid] {
			continue
		}
		visited[pid] = true

		children := readProcChildren(pid)
		queue = append(queue, children...)

		if targetMntNS != "" {
			if mnt, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", pid)); err == nil && mnt == targetMntNS {
				candidate = pid
			}
		} else {
			candidate = pid
		}
	}

	if candidate > 0 {
		leaf := deepestChildPID(candidate, 8)
		if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", leaf)); err == nil && cwd != "" {
			return cwd, true
		}
	}
	return "", false
}

func resolveContainerNamespaceShellCWD(containerPID int) (string, bool) {
	targetMntNS, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", containerPID))
	if err != nil || targetMntNS == "" {
		return "", false
	}

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return "", false
	}

	bestShellPID := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || pid == containerPID {
			continue
		}
		mnt, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/mnt", pid))
		if err != nil || mnt != targetMntNS {
			continue
		}
		commBytes, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		comm := strings.TrimSpace(string(commBytes))
		if comm == "sleep" || comm == "catatonit" || comm == "docker-init" || comm == "tini" {
			continue
		}
		if comm == "bash" || comm == "zsh" || comm == "fish" || comm == "sh" || strings.HasSuffix(comm, "sh") {
			if pid > bestShellPID {
				bestShellPID = pid
			}
		}
	}

	if bestShellPID > 0 {
		leaf := deepestChildPID(bestShellPID, 8)
		if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", leaf)); err == nil && cwd != "" {
			return cwd, true
		}
	}
	return "", false
}

func resolveProcCWD(pid int) (string, error) {
	leaf := deepestChildPID(pid, 8)
	if leaf != pid {
		if childCWD, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", leaf)); err == nil && childCWD != "" {
			return childCWD, nil
		}
	}
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err != nil || cwd == "" {
		return "", errors.New("proc cwd link unreadable")
	}
	return cwd, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
