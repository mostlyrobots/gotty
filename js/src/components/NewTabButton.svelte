<script lang="ts">
  import {
    Plus,
    ChevronDown,
    Shield,
    Box,
    Monitor,
    Terminal,
    RotateCw,
    Square,
  } from "lucide-svelte";
  import Tooltip from "./Tooltip.svelte";
  import {
    FALLBACK_CONTAINER_PLUGINS,
    type ContainerPluginStatus,
  } from "../api";

  interface Props {
    onNewTab: (mode?: string) => void;
    isHostAccess?: boolean;
    defaultMode?: string;
    plugins?: ContainerPluginStatus[];
    onRefreshContainers?: () => void;
    onStopContainer?: (id: string) => void;
    onRestartContainer?: (id: string) => void;
  }

  let {
    onNewTab,
    isHostAccess = true,
    defaultMode = "sandbox",
    plugins = FALLBACK_CONTAINER_PLUGINS,
    onRefreshContainers,
    onStopContainer,
    onRestartContainer,
  }: Props = $props();

  let menuOpen = $state(false);
  let containerEl = $state<HTMLDivElement | null>(null);
  let menuPos = $state({ top: 40, left: 100 });

  function handleSelect(mode?: string) {
    menuOpen = false;
    onNewTab(mode);
  }

  function toggleMenu(e: MouseEvent) {
    e.stopPropagation();
    if (!menuOpen) {
      if (containerEl) {
        const rect = containerEl.getBoundingClientRect();
        const maxLeft =
          typeof window !== "undefined" && window.innerWidth > 300
            ? window.innerWidth - 296
            : 1000;
        menuPos = {
          top: rect.bottom + 4,
          left: Math.max(8, Math.min(maxLeft, rect.left - 80)),
        };
      }
      onRefreshContainers?.();
    }
    menuOpen = !menuOpen;
  }
</script>

<div bind:this={containerEl} class="relative inline-flex items-center">
  <Tooltip text={`New Tab (${defaultMode}) (Alt+T)`} position="bottom">
    <button
      type="button"
      onclick={() => handleSelect(undefined)}
      data-testid="new-tab-button"
      class="flex items-center justify-center p-1.5 rounded-l-md text-[#a6adc8] hover:text-[#cdd6f4] hover:bg-[#313244] transition-colors"
    >
      <Plus class="w-4 h-4" />
    </button>
  </Tooltip>

  <Tooltip text="Session Type" position="bottom">
    <button
      type="button"
      onclick={toggleMenu}
      data-testid="new-tab-dropdown-button"
      class="flex items-center justify-center p-1 rounded-r-md text-[#a6adc8] hover:text-[#cdd6f4] hover:bg-[#313244] transition-colors border-l border-[#313244]/60"
    >
      <ChevronDown class="w-3.5 h-3.5" />
    </button>
  </Tooltip>

  {#if menuOpen}
    <!-- svelte-ignore a11y_click_events_have_key_events -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="fixed inset-0 z-40 bg-transparent"
      onclick={() => (menuOpen = false)}
    ></div>

    <div
      data-testid="new-tab-dropdown-menu"
      class="fixed z-50 w-72 py-1 bg-[#181825] border border-[#313244] rounded-md shadow-2xl text-xs text-[#cdd6f4]"
      style="top: {menuPos.top}px; left: {menuPos.left}px;"
    >
      <div
        class="px-3 py-1 text-[10px] font-semibold text-[#89b4fa] uppercase tracking-wider border-b border-[#313244]/60"
        title="Select session environment"
      >
        Session Type
      </div>

      {#each plugins as plugin (plugin.id)}
        <div
          role="button"
          tabindex="0"
          data-testid={`plugin-row-${plugin.id}`}
          onclick={() => handleSelect(plugin.id)}
          onkeydown={(e) => {
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              handleSelect(plugin.id);
            }
          }}
          title={plugin.running
            ? `${plugin.name} (Running — attach shell)`
            : `${plugin.name} (Stopped — cold start)`}
          class="w-full flex items-center justify-between gap-2 px-3 py-2 text-left hover:bg-[#313244] transition-colors cursor-pointer"
        >
          <div class="flex items-center gap-2 min-w-0 flex-1">
            {#if plugin.icon === "monitor"}
              <Monitor class="w-3.5 h-3.5 text-sky-400 shrink-0" />
            {:else if plugin.icon === "terminal"}
              <Terminal class="w-3.5 h-3.5 text-teal-400 shrink-0" />
            {:else}
              <Box class="w-3.5 h-3.5 text-emerald-400 shrink-0" />
            {/if}

            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1.5">
                <span class="font-medium text-[#cdd6f4] truncate">{plugin.name}</span>
                <span
                  data-testid={`plugin-status-dot-${plugin.id}`}
                  title={plugin.running ? "Running — attach shell" : "Stopped — cold start"}
                  class="inline-block w-2 h-2 rounded-full shrink-0 {plugin.running
                    ? 'bg-emerald-400 shadow-[0_0_6px_rgba(52,211,153,0.6)]'
                    : 'bg-[#585b70]'}"
                ></span>
              </div>
              <div class="text-[10px] text-[#a6adc8] truncate">{plugin.description}</div>
            </div>
          </div>

          {#if plugin.running}
            <div class="flex items-center gap-1 shrink-0">
              <button
                type="button"
                title="Reset / Restart Container"
                aria-label="Reset / Restart Container"
                data-testid={`plugin-restart-${plugin.id}`}
                onclick={(e) => {
                  e.stopPropagation();
                  menuOpen = false;
                  onRestartContainer?.(plugin.id);
                }}
                class="p-1 rounded text-[#a6adc8] hover:text-[#89b4fa] hover:bg-[#45475a]/60 transition-colors cursor-pointer"
              >
                <RotateCw class="w-3.5 h-3.5" />
              </button>
              <button
                type="button"
                title="Stop Container"
                aria-label="Stop Container"
                data-testid={`plugin-stop-${plugin.id}`}
                onclick={(e) => {
                  e.stopPropagation();
                  menuOpen = false;
                  onStopContainer?.(plugin.id);
                }}
                class="p-1 rounded text-[#a6adc8] hover:text-rose-400 hover:bg-rose-500/20 transition-colors cursor-pointer"
              >
                <Square class="w-3.5 h-3.5" />
              </button>
            </div>
          {/if}
        </div>
      {/each}

      {#if isHostAccess}
        {#if plugins.length > 0}
          <div class="border-t border-[#313244]/60 my-0.5"></div>
        {/if}
        <button
          type="button"
          data-testid="host-shell-option"
          onclick={() => handleSelect("host")}
          title="Launch new Host Native Shell (Direct access with sudo)"
          class="w-full flex items-center gap-2 px-3 py-2 text-left hover:bg-[#313244] transition-colors cursor-pointer"
        >
          <Shield class="w-3.5 h-3.5 text-amber-400 shrink-0" />
          <div>
            <div class="font-medium text-[#cdd6f4]">Host Native Shell</div>
            <div class="text-[10px] text-[#a6adc8]">Host direct access (requires sudo)</div>
          </div>
        </button>
      {/if}
    </div>
  {/if}
</div>
