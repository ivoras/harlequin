<script lang="ts">
  // Developer-only: the requests the agent filed with developer_request
  // (missing tools, permissions, features), each editable and deletable.
  import { onMount } from "svelte";
  import { api } from "../lib/api";
  import { toast } from "../lib/stores";
  import { renderMarkdown } from "../lib/markdown";
  import type { DeveloperRequest } from "../lib/types";

  let items = $state<DeveloperRequest[]>([]);
  let loading = $state(true);
  let editing = $state<number | null>(null);
  let draft = $state("");

  async function load() {
    try {
      items = await api.developerRequests();
    } catch (e) {
      toast((e as Error).message, "error");
    } finally {
      loading = false;
    }
  }
  onMount(load);

  function edit(d: DeveloperRequest) {
    editing = d.id;
    draft = d.request;
  }
  async function save(d: DeveloperRequest) {
    try {
      await api.updateDeveloperRequest(d.id, draft.trim());
      d.request = draft.trim();
      editing = null;
    } catch (e) {
      toast((e as Error).message, "error");
    }
  }
  async function del(d: DeveloperRequest) {
    if (!confirm("Delete this request?")) return;
    try {
      await api.deleteDeveloperRequest(d.id);
      items = items.filter((x) => x.id !== d.id);
    } catch (e) {
      toast((e as Error).message, "error");
    }
  }
</script>

<section class="panel">
  <div class="container col">
    <div class="row">
      <h3 style="margin:0;">Developer requests</h3>
      {#if !loading}<span class="muted small">{items.length} total</span>{/if}
      <span class="spacer"></span>
      <button class="small" onclick={load}>Refresh</button>
    </div>
    <p class="muted small" style="margin:0;">Tools, permissions and features the assistant asked for while working with users.</p>

    {#if !loading && items.length === 0}
      <div class="muted">No requests yet.</div>
    {/if}
    <div class="list">
      {#each items as d (d.id)}
        <div class="card col" style="gap:6px;">
          <div class="row small" style="gap:8px;">
            <span class="muted" style="flex:1;">#{d.id} · {d.email || `user ${d.user_id} (deleted account)`} · {new Date(d.created_at).toLocaleString()}</span>
            {#if editing !== d.id}
              <button class="small" onclick={() => edit(d)}>Edit</button>
              <button class="ghost danger small" onclick={() => del(d)}>Delete</button>
            {/if}
          </div>
          {#if editing === d.id}
            <textarea rows="4" bind:value={draft} aria-label="Request text"></textarea>
            <div class="row small" style="gap:6px; justify-content:flex-end;">
              <button class="ghost small" onclick={() => (editing = null)}>Cancel</button>
              <button class="primary small" onclick={() => save(d)} disabled={!draft.trim()}>Save</button>
            </div>
          {:else}
            <div class="md">{@html renderMarkdown(d.request)}</div>
          {/if}
        </div>
      {/each}
    </div>
  </div>
</section>
