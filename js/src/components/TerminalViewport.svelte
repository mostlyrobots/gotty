<script lang="ts">
  import { Plus, Terminal } from "lucide-svelte";
  import XtermInstance from "./XtermInstance.svelte";
  import type { SessionTab, UserConfig } from "../api";
  import type { DownloadEvent } from "../osc7777";

  interface Props {
    tabs: SessionTab[];
    activeTabId: string;
    userConfig: UserConfig;
    onOsc7777: (dl: DownloadEvent) => void;
    onToast: (text: string, type?: "success" | "error") => void;
    onStatusChange: (id: string, connected: boolean) => void;
    onNewTab?: (mode?: string) => void;
  }

  let {
    tabs,
    activeTabId,
    userConfig,
    onOsc7777,
    onToast,
    onStatusChange,
    onNewTab,
  }: Props = $props();
</script>

<main class="relative flex-1 min-h-0 w-full bg-[#1e1e2e] overflow-hidden">
  {#if tabs.length === 0}
    <div
      data-testid="empty-viewport-state"
      class="flex flex-col items-center justify-center h-full w-full text-center px-6 select-none"
    >
      <div class="p-3 rounded-full bg-[#181825] border border-[#313244] mb-3 text-[#89b4fa]">
        <Terminal class="w-6 h-6" />
      </div>
      <h2 class="text-sm font-semibold text-[#cdd6f4] mb-1">No Active Terminal Sessions</h2>
      <p class="text-xs text-[#a6adc8] max-w-sm mb-4">
        All sessions have been closed or stopped. Start a new shell session or pick a container environment from the top bar.
      </p>
      {#if onNewTab}
        <button
          type="button"
          data-testid="empty-viewport-new-tab"
          onclick={() => onNewTab()}
          class="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-md bg-[#89b4fa] text-[#11111b] text-xs font-semibold hover:bg-[#b4befe] transition-colors cursor-pointer"
        >
          <Plus class="w-3.5 h-3.5" />
          <span>New Terminal Session</span>
        </button>
      {/if}
    </div>
  {:else}
    {#each tabs as tab (tab.id)}
      <!-- Tab containers stay laid out (visibility:hidden, not display:none) so FitAddon measures real pixel dimensions instead of "100%" -> 10x5 -->
      <div
        class="absolute inset-0"
        class:invisible={tab.id !== activeTabId}
        class:pointer-events-none={tab.id !== activeTabId}
        aria-hidden={tab.id !== activeTabId}
      >
        <XtermInstance
          session={tab}
          active={tab.id === activeTabId}
          {userConfig}
          {onOsc7777}
          {onToast}
          {onStatusChange}
        />
      </div>
    {/each}
  {/if}
</main>
