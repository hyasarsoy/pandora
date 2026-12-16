<script lang="ts">
  import { untrack } from 'svelte';
  import { page } from '$app/state';
  import { apiGet, apiDelete, apiErrorText, asList } from '#lib/api.ts';
  import { fmtRelative } from '#lib/format.ts';
  import { getClientContext } from '#lib/clientContext.ts';
  import VaultLocked from '#lib/components/VaultLocked.svelte';
  import VaultEntryDialog from '#lib/components/VaultEntryDialog.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import ErrorBox from '#lib/components/ErrorBox.svelte';
  import Spinner from '#lib/components/Spinner.svelte';
  import { vaultUnlocked, pushToast } from '#lib/stores.ts';
  import { isSshCredentialKey } from '#lib/vault.ts';

  type VaultKey = { id: number; client_id?: string; key: string; created_by?: string; created_at?: string };

  const ctx = getClientContext();
  let entries: VaultKey[] = $state([]);
  let loading = $state(false);
  let error = $state('');
  // null: closed; 'new': add; a number: edit that entry.
  let dialog: null | 'new' | number = $state(null);

  let clientId = $derived(page.params.id ?? '');
  let clientLabel = $derived(ctx?.client?.name || '');

  let seq = 0;
  async function load(id: string) {
    const mine = ++seq;
    loading = true;
    error = '';
    try {
      // Entries of this client and those valid for every client (empty client_id).
      const [own, shared] = await Promise.all([
        apiGet<unknown>(`/vault?filter[client_id]=${encodeURIComponent(id)}&sort=key`),
        apiGet<unknown>(`/vault?sort=key`)
      ]);
      const global = asList<VaultKey>(shared).filter((e) => !e.client_id);
      if (mine === seq) entries = [...asList<VaultKey>(own), ...global];
    } catch (err) {
      if (mine !== seq) return;
      entries = [];
      error = err instanceof Error ? err.message : String(err);
    } finally {
      if (mine === seq) loading = false;
    }
  }

  // The vault only lists entries while it is unlocked.
  $effect(() => {
    const id = page.params.id;
    if (id && $vaultUnlocked) untrack(() => load(id));
  });

  async function remove(e: VaultKey) {
    const scope = e.client_id ? 'this client' : 'every client';
    if (!confirm(`Delete vault entry "${e.key}" (valid for ${scope})? This cannot be undone.`)) return;
    try {
      await apiDelete(`/vault/${e.id}`);
      pushToast('good', 'Vault entry deleted.');
    } catch (err) {
      pushToast('bad', apiErrorText(err));
    }
    await load(clientId);
  }

  function saved() {
    dialog = null;
    load(clientId);
  }
</script>

{#if !$vaultUnlocked}
  <VaultLocked what="Per-client documents" plural />
{:else}
  <div class="flex justify-between items-center mb-3">
    <p class="text-sm text-slate-400">
      Stored encrypted in the vault. Entries for all clients are listed too.
    </p>
    <button class="btn btn-primary" onclick={() => (dialog = 'new')}>Add entry</button>
  </div>

  {#if loading}
    <div class="p-8 flex justify-center"><Spinner /></div>
  {:else if error}
    <ErrorBox message={error} />
  {:else if !entries.length}
    <EmptyState
      title="No documents yet"
      detail="Add an entry to store a note, a password or an ssh:<user name> login for the browser terminal."
    />
  {:else}
    <div class="card overflow-x-auto">
      <table class="tbl">
        <thead><tr><th>Key</th><th>Valid for</th><th>Created by</th><th>Created</th><th></th></tr></thead>
        <tbody>
          {#each entries as e (e.id)}
            <tr>
              <td class="font-mono">
                {e.key}
                {#if isSshCredentialKey(e.key)}<span class="ml-2 text-xs text-slate-400">terminal login</span>{/if}
              </td>
              <td class="text-xs">{e.client_id ? 'This client' : 'All clients'}</td>
              <td>{e.created_by || '—'}</td>
              <td class="text-slate-400">{fmtRelative(e.created_at)}</td>
              <td class="text-right whitespace-nowrap">
                <button class="btn btn-ghost text-xs" aria-label={`Edit vault entry ${e.key}`}
                        onclick={() => (dialog = e.id)}>Edit</button>
                <button class="btn btn-danger text-xs" aria-label={`Delete vault entry ${e.key}`}
                        onclick={() => remove(e)}>Delete</button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}

  {#if dialog !== null}
    <VaultEntryDialog
      entryId={dialog === 'new' ? null : dialog}
      {clientId}
      {clientLabel}
      onclose={() => (dialog = null)}
      onsaved={saved}
    />
  {/if}
{/if}
