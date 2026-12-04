import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { mount, unmount, flushSync } from "svelte";
import { DEFAULT_USER_CONFIG, type ContainerPluginStatus, type SessionTab } from "../api";

// Avoid transforming all 1,700 icons from lucide-svelte barrel during unit tests
vi.mock("lucide-svelte", () => {
    const makeIcon = (iconName: string) => {
        return function IconStub(anchor: Comment) {
            const span = document.createElement("span");
            span.setAttribute("data-lucide-icon", iconName);
            anchor.parentNode?.insertBefore(span, anchor);
        };
    };
    const names = [
        "Plus",
        "ChevronDown",
        "Shield",
        "Box",
        "Monitor",
        "Terminal",
        "RotateCw",
        "Square",
        "X",
        "Pencil",
        "Copy",
        "Settings",
        "Upload",
        "User",
        "CheckCircle2",
        "AlertCircle",
        "UploadCloud",
        "Save",
        "Sparkles",
        "ExternalLink",
        "Globe",
    ];
    const exportsObj: Record<string, any> = {};
    for (const n of names) {
        exportsObj[n] = makeIcon(n);
    }
    return exportsObj;
});

// Lightweight mocks for xterm / WebTTY so App.svelte mounts cleanly in jsdom
vi.mock("../xterm", () => ({
    GoTTYXterm: class {
        term = {
            onSelectionChange: () => ({ dispose: () => {} }),
            hasSelection: () => false,
            getSelection: () => "",
            attachCustomKeyEventHandler: () => {},
            paste: () => {},
        };
        onOsc7777 = null;
        setPreferences() {}
        refit() {}
        fit() {}
        focus() {}
        close() {}
    },
}));

vi.mock("../webtty", () => ({
    protocols: [],
    WebTTY: class {
        onConnect: (() => void) | null = null;
        onDisconnect: (() => void) | null = null;
        open() {
            return () => {};
        }
    },
}));

vi.mock("../websocket", () => ({
    ConnectionFactory: class {},
}));

import NewTabButton from "../components/NewTabButton.svelte";
import TabItem from "../components/TabItem.svelte";
import SettingsDrawer from "../components/SettingsDrawer.svelte";
import App from "../App.svelte";

const SAMPLE_PLUGINS: ContainerPluginStatus[] = [
    {
        id: "sandbox",
        name: "Sandbox Shell",
        description: "Lightweight Ubuntu CLI container",
        icon: "box",
        running: true,
    },
    {
        id: "kdeneon",
        name: "KDE Neon Desktop",
        description: "Plasma 6 Wayland + Webshine Gateway",
        icon: "monitor",
        running: false,
    },
    {
        id: "devtools",
        name: "Dev CLI",
        description: "Terminal tools image",
        icon: "terminal",
        running: true,
    },
];

describe("Container Plugins UI Components", () => {
    let target: HTMLDivElement;
    let instance: Record<string, any> | null = null;

    beforeEach(() => {
        vi.restoreAllMocks();
        HTMLCanvasElement.prototype.getContext = (() => null) as any;
        // Polyfill Web Animations API used by Svelte 5 transitions in jsdom
        Element.prototype.animate = function () {
            const anim: any = {
                onfinish: null,
                cancel: () => {},
                finish: () => {
                    anim.onfinish?.();
                },
            };
            queueMicrotask(() => {
                anim.onfinish?.();
            });
            return anim;
        };
        target = document.createElement("div");
        document.body.appendChild(target);
        instance = null;
    });

    afterEach(() => {
        if (instance) {
            unmount(instance);
            instance = null;
        }
        target.remove();
    });

    it("NewTabButton refreshes containers on open, renders live status dots & inline stop/restart controls, and spawns plugin tabs", () => {
        const onNewTab = vi.fn();
        const onRefreshContainers = vi.fn();
        const onStopContainer = vi.fn();
        const onRestartContainer = vi.fn();

        instance = mount(NewTabButton, {
            target,
            props: {
                onNewTab,
                isHostAccess: true,
                defaultMode: "sandbox",
                plugins: SAMPLE_PLUGINS,
                onRefreshContainers,
                onStopContainer,
                onRestartContainer,
            },
        });
        flushSync();

        const dropdownBtn = target.querySelector(
            '[data-testid="new-tab-dropdown-button"]'
        ) as HTMLButtonElement;
        expect(dropdownBtn).toBeTruthy();

        dropdownBtn.click();
        flushSync();

        expect(onRefreshContainers).toHaveBeenCalledTimes(1);

        // Verify icons & status dots
        const sandboxRow = target.querySelector('[data-testid="plugin-row-sandbox"]')!;
        const kdeRowEl = target.querySelector('[data-testid="plugin-row-kdeneon"]')!;
        const devRowEl = target.querySelector('[data-testid="plugin-row-devtools"]')!;
        expect(sandboxRow.querySelector('[data-lucide-icon="Box"]')).toBeTruthy();
        expect(kdeRowEl.querySelector('[data-lucide-icon="Monitor"]')).toBeTruthy();
        expect(devRowEl.querySelector('[data-lucide-icon="Terminal"]')).toBeTruthy();

        const sandboxDot = target.querySelector('[data-testid="plugin-status-dot-sandbox"]')!;
        const kdeDot = target.querySelector('[data-testid="plugin-status-dot-kdeneon"]')!;
        expect(sandboxDot.className).toContain("bg-emerald-400");
        expect(kdeDot.className).toContain("bg-[#585b70]");

        // Running plugin ("sandbox") shows RotateCw & Square buttons; stopped ("kdeneon") does not
        const sandboxRestart = target.querySelector(
            '[data-testid="plugin-restart-sandbox"]'
        ) as HTMLButtonElement;
        const sandboxStop = target.querySelector(
            '[data-testid="plugin-stop-sandbox"]'
        ) as HTMLButtonElement;
        expect(sandboxRestart?.getAttribute("title")).toBe("Reset / Restart Container");
        expect(sandboxStop?.getAttribute("title")).toBe("Stop Container");
        expect(target.querySelector('[data-testid="plugin-restart-kdeneon"]')).toBeNull();
        expect(target.querySelector('[data-testid="plugin-stop-kdeneon"]')).toBeNull();

        // Host Native Shell rendered when isHostAccess=true
        expect(target.querySelector('[data-testid="host-shell-option"]')).toBeTruthy();

        // Clicking inline Stop stops propagation (does NOT call onNewTab)
        sandboxStop.click();
        flushSync();
        expect(onStopContainer).toHaveBeenCalledWith("sandbox");
        expect(onNewTab).not.toHaveBeenCalled();

        // Re-open menu and test inline Restart
        dropdownBtn.click();
        flushSync();
        expect(onRefreshContainers).toHaveBeenCalledTimes(2);
        const devtoolsRestart = target.querySelector(
            '[data-testid="plugin-restart-devtools"]'
        ) as HTMLButtonElement;
        devtoolsRestart.click();
        flushSync();
        expect(onRestartContainer).toHaveBeenCalledWith("devtools");
        expect(onNewTab).not.toHaveBeenCalled();

        // Re-open menu and click plugin row directly
        dropdownBtn.click();
        flushSync();
        const kdeRow = target.querySelector('[data-testid="plugin-row-kdeneon"]') as HTMLElement;
        kdeRow.click();
        flushSync();
        expect(onNewTab).toHaveBeenCalledWith("kdeneon");
    });

    it("NewTabButton hides Host Native Shell when isHostAccess is false", () => {
        instance = mount(NewTabButton, {
            target,
            props: {
                onNewTab: vi.fn(),
                isHostAccess: false,
                plugins: SAMPLE_PLUGINS,
            },
        });
        flushSync();

        const dropdownBtn = target.querySelector(
            '[data-testid="new-tab-dropdown-button"]'
        ) as HTMLButtonElement;
        dropdownBtn.click();
        flushSync();

        expect(target.querySelector('[data-testid="host-shell-option"]')).toBeNull();
    });

    it("TabItem renders Monitor (sky-400) for monitor plugins/kdeneon, Shield (amber-400) for host, and Box (emerald-400) otherwise", () => {
        const makeTab = (id: string, mode: string): SessionTab => ({
            id,
            name: id,
            mode,
            connected: true,
        });

        instance = mount(TabItem, {
            target,
            props: {
                tab: makeTab("t1", "kdeneon"),
                active: true,
                plugins: SAMPLE_PLUGINS,
                onSelect: vi.fn(),
                onClose: vi.fn(),
                onRename: vi.fn(),
            },
        });
        flushSync();
        const monitorIcon = target.querySelector('[data-testid="tab-icon-monitor"]')!;
        expect(monitorIcon).toBeTruthy();
        expect(monitorIcon.className).toContain("text-sky-400");
        unmount(instance);

        instance = mount(TabItem, {
            target,
            props: {
                tab: makeTab("t2", "host"),
                active: false,
                plugins: SAMPLE_PLUGINS,
                onSelect: vi.fn(),
                onClose: vi.fn(),
                onRename: vi.fn(),
            },
        });
        flushSync();
        const hostIcon = target.querySelector('[data-testid="tab-icon-host"]')!;
        expect(hostIcon).toBeTruthy();
        expect(hostIcon.className).toContain("text-amber-400");
        unmount(instance);

        instance = mount(TabItem, {
            target,
            props: {
                tab: makeTab("t3", "sandbox"),
                active: false,
                plugins: SAMPLE_PLUGINS,
                onSelect: vi.fn(),
                onClose: vi.fn(),
                onRename: vi.fn(),
            },
        });
        flushSync();
        const boxIcon = target.querySelector('[data-testid="tab-icon-box"]')!;
        expect(boxIcon).toBeTruthy();
        expect(boxIcon.className).toContain("text-emerald-400");
    });

    it("SettingsDrawer populates Default Shell Environment dynamically from plugins and isHostAccess", () => {
        const cfg = structuredClone(DEFAULT_USER_CONFIG);
        cfg.session.default_mode = "kdeneon";

        instance = mount(SettingsDrawer, {
            target,
            props: {
                open: true,
                config: cfg,
                plugins: SAMPLE_PLUGINS,
                isHostAccess: true,
                onClose: vi.fn(),
                onSave: vi.fn().mockResolvedValue(undefined),
            },
        });
        flushSync();

        const select = target.querySelector(
            '[data-testid="default-mode-select"]'
        ) as HTMLSelectElement;
        expect(select).toBeTruthy();
        const values = Array.from(select.options).map((o) => o.value);
        expect(values).toEqual(["sandbox", "kdeneon", "devtools", "host"]);
        const hostLabel = Array.from(select.options).find((o) => o.value === "host")?.textContent;
        expect(hostLabel).toContain("Host Direct Shell (Requires Sudo)");
        expect(select.value).toBe("kdeneon");
        unmount(instance);

        // Without host access, "host" option is excluded
        instance = mount(SettingsDrawer, {
            target,
            props: {
                open: true,
                config: cfg,
                plugins: SAMPLE_PLUGINS,
                isHostAccess: false,
                onClose: vi.fn(),
                onSave: vi.fn().mockResolvedValue(undefined),
            },
        });
        flushSync();

        const selectNoHost = target.querySelector(
            '[data-testid="default-mode-select"]'
        ) as HTMLSelectElement;
        const valuesNoHost = Array.from(selectNoHost.options).map((o) => o.value);
        expect(valuesNoHost).toEqual(["sandbox", "kdeneon", "devtools"]);
    });

    it("App stopping the only running container leaves tabs empty with empty-state prompt (does NOT auto-respawn) and supports restart", async () => {
        let sandboxRunning = true;
        const fetchSpy = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
            const url = String(input);
            const method = init?.method || "GET";

            if (url === "./api/user/config" && method === "GET") {
                return { ok: true, json: async () => structuredClone(DEFAULT_USER_CONFIG) } as any;
            }
            if (url === "./api/containers" && method === "GET") {
                return {
                    ok: true,
                    json: async () => ({
                        is_host_access: true,
                        plugins: [
                            {
                                id: "sandbox",
                                name: "Sandbox Shell",
                                description: "Lightweight Ubuntu CLI container",
                                icon: "box",
                                running: sandboxRunning,
                            },
                            {
                                id: "kdeneon",
                                name: "KDE Neon Desktop",
                                description: "Plasma 6 Wayland + Webshine Gateway",
                                icon: "monitor",
                                running: true,
                            },
                        ],
                    }),
                } as any;
            }
            if (url === "./api/sessions" && method === "GET") {
                return {
                    ok: true,
                    json: async () => [
                        {
                            id: "sess-sandbox-1",
                            name: "Session 1",
                            username: "lcoady",
                            mode: "sandbox",
                            is_host_access: true,
                        },
                    ],
                } as any;
            }
            if (url === "./api/containers/sandbox/stop" && method === "POST") {
                sandboxRunning = false;
                return {
                    ok: true,
                    json: async () => ({ status: "stopped", closed_sessions: 1 }),
                } as any;
            }
            if (url === "./api/containers/kdeneon/restart" && method === "POST") {
                return {
                    ok: true,
                    json: async () => ({
                        id: "sess-kde-restarted",
                        session_id: "sess-kde-restarted",
                        name: "Session 1",
                        username: "lcoady",
                        mode: "kdeneon",
                        is_host_access: true,
                        created_at: "2026-12-04T01:35:00Z",
                    }),
                } as any;
            }
            if (url === "./api/preview" && method === "GET") {
                return { ok: false, status: 404 } as any;
            }
            throw new Error(`Unexpected fetch: ${method} ${url}`);
        });
        globalThis.fetch = fetchSpy as any;

        instance = mount(App, { target });
        // Allow async initSessionWorkspace promises to settle
        await vi.waitFor(() => {
            flushSync();
            expect(target.querySelectorAll('[data-testid="session-tab"]').length).toBe(1);
        });

        // Open NewTabButton dropdown and stop "sandbox"
        const dropdownBtn = target.querySelector(
            '[data-testid="new-tab-dropdown-button"]'
        ) as HTMLButtonElement;
        dropdownBtn.click();
        flushSync();

        const stopBtn = target.querySelector(
            '[data-testid="plugin-stop-sandbox"]'
        ) as HTMLButtonElement;
        expect(stopBtn).toBeTruthy();
        stopBtn.click();

        await vi.waitFor(() => {
            flushSync();
            expect(target.querySelectorAll('[data-testid="session-tab"]').length).toBe(0);
            expect(target.querySelector('[data-testid="empty-viewport-state"]')).toBeTruthy();
        });

        // Verify POST ./api/sessions was NEVER called after stopping the container
        const postSessionCalls = fetchSpy.mock.calls.filter(
            ([u, opts]) => String(u) === "./api/sessions" && opts?.method === "POST"
        );
        expect(postSessionCalls.length).toBe(0);

        // Now open dropdown again and restart "kdeneon" -> spawns & activates new kdeneon tab
        dropdownBtn.click();
        flushSync();
        const restartKdeBtn = target.querySelector(
            '[data-testid="plugin-restart-kdeneon"]'
        ) as HTMLButtonElement;
        expect(restartKdeBtn).toBeTruthy();
        restartKdeBtn.click();

        await vi.waitFor(() => {
            flushSync();
            expect(target.querySelectorAll('[data-testid="session-tab"]').length).toBe(1);
            expect(target.querySelector('[data-testid="tab-icon-monitor"]')).toBeTruthy();
            expect(target.querySelector('[data-testid="empty-viewport-state"]')).toBeNull();
        });
    });

    it("App falls back to sandbox plugin + isHostAccess=true when /api/containers is offline", async () => {
        globalThis.fetch = vi.fn().mockRejectedValue(new Error("offline")) as any;

        instance = mount(App, { target });
        await vi.waitFor(() => {
            flushSync();
            expect(target.querySelectorAll('[data-testid="session-tab"]').length).toBe(1);
        });

        const dropdownBtn = target.querySelector(
            '[data-testid="new-tab-dropdown-button"]'
        ) as HTMLButtonElement;
        dropdownBtn.click();
        flushSync();

        expect(target.querySelector('[data-testid="plugin-row-sandbox"]')).toBeTruthy();
        expect(target.querySelector('[data-testid="host-shell-option"]')).toBeTruthy();
    });
});
