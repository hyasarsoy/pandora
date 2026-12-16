<script lang="ts">
  import { onMount } from 'svelte';
  import { apiGet, apiPost, apiPut, apiErrorText } from '#lib/api.ts';
  import { modal } from '#lib/dialog.ts';
  import { pushToast } from '#lib/stores.ts';
  import { VAULT_TYPES, vaultPayload, type VaultType } from '#lib/vault.ts';
  import Spinner from './Spinner.svelte';

  type FullEntry = {
    id: number;
    key?: string;
    value?: string;
    type?: VaultType;
    client_id?: string;
    required_group?: string;
  };

  let {
    entryId = null,
    clientId = '',
    clientLabel = '',
    onclose,
    onsaved
  }: {
    /** Edit this entry; null adds a new one. */
    entryId?: number | null;
    /** On a client's page: the client a new entry belongs to. */
    clientId?: string;
    /** Name shown for that client. */
    clientLabel?: string;
    onclose: () => void;
    onsaved: () => void;
  } = $props();

  let editing = $derived(entryId !== null);
  let key = $state('');
  let value = $state('');
  let type = $state<VaultType>('secret');
  let requiredGroup = $state('');
  // Scope: this client only, every client, or (on the vault page) a client id.
  let onlyThisClient = $state(true);
  let otherClientId = $state('');
  let showValue = $state(false);
  let loading = $state(false);
  let saving = $state(false);
  let error = $state('');

  onMount(async () => {
    if (entryId === null) return;
    loading = true;
    try {
      const e = await apiGet<FullEntry>(`/vault/${entryId}`);
      key = e.key ?? '';
      value = e.value ?? '';
      type = (e.type as VaultType) ?? 'secret';
      requiredGroup = e.required_group ?? '';
      if (clientId) onlyThisClient = (e.client_id ?? '') === clientId;
      else otherClientId = e.client_id ?? '';
    } catch (err) {
      error = 'Could not read the entry: ' + apiErrorText(err);
    } finally {
      loading = false;
    }
  });

  function scopeClientId(): string {
    if (clientId) return onlyThisClient ? clientId : '';
    return otherClientId;
  }

  async function submit(e: Event) {
    e.preventDefault();
    error = '';
    const r = vaultPayload({ key, value, type, clientId: scopeClientId(), requiredGroup });
    if (!r.payload) {
      error = r.error ?? 'Invalid entry.';
      return;
    }
    saving = true;
    try {
      if (editing) await apiPut(`/vault/${entryId}`, r.payload);
      else await apiPost('/vault', r.payload);
      // The value leaves the page with the dialog.
      value = '';
      pushToast('good', editing ? 'Vault entry updated.' : 'Vault entry added.');
      onsaved();
    } catch (err) {
      error = apiErrorText(err);
    } finally {
      saving = false;
    }
  }

  function close() {
    if (saving) return;
    value = '';
    onclose();
  }

  let multiline = $derived(type === 'text' || type === 'markdown');
</script>

<dialog class="m-auto w-[calc(100%-2rem)] max-w-lg max-h-[calc(100dvh-2rem)] overflow-y-auto bg-transparent p-0 text-inherit backdrop:bg-slate-950/70"
        aria-labelledby="vault-entry-title"
        use:modal
        oncancel={(e) => { e.preventDefault(); close(); }}
        onclick={(e) => { if (e.target === e.currentTarget) close(); }}>
  <div class="card p-6 space-y-4">
    <h2 id="vault-entry-title" class="text-lg font-semibold">
      {editing ? 'Edit vault entry' : 'Add vault entry'}
    </h2>

    {#if loading}
      <div class="flex justify-center p-4"><Spinner /></div>
    {:else}
      <form class="space-y-3" onsubmit={submit}>
        <div>
          <label class="block text-xs uppercase tracking-wide text-slate-400 mb-1" for="vault-key">Key</label>
          <input id="vault-key" class="w-full font-mono" type="text" autocomplete="off" data-autofocus
                 bind:value={key} placeholder="ssh:root" required />
          <p class="text-xs text-slate-500 mt-1">
            Use <code>ssh:&lt;user name&gt;</code> with the user's password or private key to let the
            browser terminal log in without asking.
          </p>
        </div>

        <div>
          <label class="block text-xs uppercase tracking-wide text-slate-400 mb-1" for="vault-type">Type</label>
          <select id="vault-type" class="w-full" bind:value={type}>
            {#each VAULT_TYPES as t (t)}<option value={t}>{t}</option>{/each}
          </select>
        </div>

        <div>
          <label class="block text-xs uppercase tracking-wide text-slate-400 mb-1" for="vault-value">Value</label>
          {#if multiline}
            <textarea id="vault-value" class="w-full font-mono min-h-40" bind:value spellcheck="false" required></textarea>
          {:else}
            <div class="flex gap-2">
              {#if type === 'secret' && !showValue}
                <input id="vault-value" class="w-full font-mono" type="password" autocomplete="new-password"
                       bind:value required />
              {:else}
                <input id="vault-value" class="w-full font-mono" type="text" autocomplete="off" spellcheck="false"
                       bind:value required />
              {/if}
              {#if type === 'secret'}
                <button type="button" class="btn btn-ghost text-xs whitespace-nowrap"
                        onclick={() => (showValue = !showValue)}>
                  {showValue ? 'Hide' : 'Show'}
                </button>
              {/if}
            </div>
          {/if}
          {#if type === 'secret'}
            <p class="text-xs text-slate-500 mt-1">
              For a private key, choose the type text and paste the whole PEM block.
            </p>
          {/if}
        </div>

        <fieldset class="space-y-2">
          <legend class="block text-xs uppercase tracking-wide text-slate-400 mb-1">Valid for</legend>
          {#if clientId}
            <label class="flex gap-2 items-center cursor-pointer text-sm">
              <input type="radio" name="vault-scope" checked={onlyThisClient} onchange={() => (onlyThisClient = true)} />
              This client only{clientLabel ? ` (${clientLabel})` : ''}
            </label>
            <label class="flex gap-2 items-center cursor-pointer text-sm">
              <input type="radio" name="vault-scope" checked={!onlyThisClient} onchange={() => (onlyThisClient = false)} />
              All clients
            </label>
          {:else}
            <input class="w-full font-mono" type="text" autocomplete="off" bind:value={otherClientId}
                   aria-label="Client ID" placeholder="Client ID, empty for all clients" />
          {/if}
        </fieldset>

        <div>
          <label class="block text-xs uppercase tracking-wide text-slate-400 mb-1" for="vault-group">Required group</label>
          <input id="vault-group" class="w-full" type="text" autocomplete="off" bind:value={requiredGroup}
                 placeholder="Optional" />
          <p class="text-xs text-slate-500 mt-1">Only members of this user group can read the value.</p>
        </div>

        {#if error}<p class="text-sm text-red-400" role="alert">{error}</p>{/if}

        <div class="flex justify-end gap-2 pt-2">
          <button type="button" class="btn btn-ghost" onclick={close} disabled={saving}>Cancel</button>
          <button type="submit" class="btn btn-primary" disabled={saving}>
            {#if saving}<Spinner />{/if}{editing ? 'Save' : 'Add'}
          </button>
        </div>
      </form>
    {/if}
  </div>
</dialog>
