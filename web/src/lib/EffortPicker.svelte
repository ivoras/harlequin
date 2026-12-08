<script lang="ts">
  // Reasoning effort for the user's prompts, shared by the desktop and mobile
  // composers. The pick is saved to the user's config, so every client (and
  // the next visit) starts with it; until then it shows the server's default.
  import { onMount } from "svelte";
  import { api } from "./api";
  import { reasoningEffort, toast } from "./stores";
  import { REASONING_EFFORT_KEY } from "./types";

  onMount(() => {
    api.getConfig().then((c) => reasoningEffort.set(c[REASONING_EFFORT_KEY] ?? "")).catch(() => {});
  });

  async function pick(e: Event) {
    const v = (e.currentTarget as HTMLSelectElement).value;
    reasoningEffort.set(v);
    try {
      await api.setConfig(REASONING_EFFORT_KEY, v);
    } catch (err) {
      toast(`reasoning effort not saved: ${(err as Error).message}`, "error");
    }
  }
</script>

<select class="effort" value={$reasoningEffort} onchange={pick} title="How hard the model thinks about your messages" aria-label="Reasoning effort">
  <option value="low">Low reasoning</option>
  <option value="medium">Medium reasoning</option>
  <option value="high">High reasoning</option>
</select>

<style>
  .effort { font-size: 12px; padding: 2px 4px; border-radius: 6px; background: var(--surface-2); color: inherit; border: 1px solid var(--border); }
</style>
