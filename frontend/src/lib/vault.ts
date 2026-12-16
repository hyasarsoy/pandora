// Helpers for the vault entry form. The server rules live in
// server/vault/validate.go: key, value and type are required, and the type is
// one of the four below. An empty client_id makes an entry valid for every
// client; the browser ssh terminal reads entries whose key is ssh:<username>.

export const VAULT_TYPES = ['secret', 'string', 'text', 'markdown'] as const;
export type VaultType = (typeof VAULT_TYPES)[number];

export type VaultFormInput = {
  key: string;
  value: string;
  type: VaultType;
  clientId: string;
  requiredGroup: string;
};

export type VaultPayload = {
  key: string;
  value: string;
  type: VaultType;
  client_id: string;
  required_group: string;
};

/** Build the POST/PUT /vault body, or return the first problem to show. */
export function vaultPayload(input: VaultFormInput): { payload?: VaultPayload; error?: string } {
  const key = input.key.trim();
  if (!key) return { error: 'Key is required.' };
  if (input.value === '') return { error: 'Value is required.' };
  if (!VAULT_TYPES.includes(input.type)) return { error: 'Choose a type.' };
  if (key.startsWith('ssh:') && key.length === 4) {
    return { error: 'Add the user name after ssh:, for example ssh:root.' };
  }
  return {
    payload: {
      key,
      value: input.value,
      type: input.type,
      client_id: input.clientId.trim(),
      required_group: input.requiredGroup.trim()
    }
  };
}

/** True for a key the browser ssh terminal offers as a stored login. */
export function isSshCredentialKey(key: string | undefined): boolean {
  return !!key && key.startsWith('ssh:') && key.length > 4;
}
