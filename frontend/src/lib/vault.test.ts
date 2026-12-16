import { describe, expect, it } from 'vitest';
import { isSshCredentialKey, vaultPayload } from './vault';

const base = { key: 'ssh:root', value: 's3cret', type: 'secret' as const, clientId: 'abc', requiredGroup: '' };

describe('vaultPayload', () => {
  it('builds the request body', () => {
    expect(vaultPayload(base).payload).toEqual({
      key: 'ssh:root',
      value: 's3cret',
      type: 'secret',
      client_id: 'abc',
      required_group: ''
    });
  });

  it('trims the key, client and group but keeps the value as typed', () => {
    const r = vaultPayload({ ...base, key: '  note ', value: ' x ', clientId: ' ', requiredGroup: ' Admins ' });
    expect(r.payload).toMatchObject({ key: 'note', value: ' x ', client_id: '', required_group: 'Admins' });
  });

  it('rejects a missing key or value', () => {
    expect(vaultPayload({ ...base, key: '  ' }).error).toBeTruthy();
    expect(vaultPayload({ ...base, value: '' }).error).toBeTruthy();
  });

  it('rejects an unknown type', () => {
    expect(vaultPayload({ ...base, type: 'binary' as never }).error).toBeTruthy();
  });

  it('rejects ssh: without a user name', () => {
    expect(vaultPayload({ ...base, key: 'ssh:' }).error).toMatch(/user name/);
  });
});

describe('isSshCredentialKey', () => {
  it('matches ssh:<username> only', () => {
    expect(isSshCredentialKey('ssh:root')).toBe(true);
    expect(isSshCredentialKey('ssh:')).toBe(false);
    expect(isSshCredentialKey('notes')).toBe(false);
    expect(isSshCredentialKey(undefined)).toBe(false);
  });
});
