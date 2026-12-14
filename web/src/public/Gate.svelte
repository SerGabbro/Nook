<script lang="ts" generics="T">
  import type { Snippet } from 'svelte';
  import { api, ApiError, errorMessage } from '../lib/api';
  import AuthCard from '../lib/components/AuthCard.svelte';
  import Button from '../lib/components/Button.svelte';
  import Input from '../lib/components/Input.svelte';

  // What both public pages do first: ask the server about the link, then
  // show the page, the password form, or "no longer available". The server
  // gives the same answer for unknown, expired, revoked and used-up links,
  // and so does this.
  let { base, children }: { base: string; children: Snippet<[T, () => void]> } = $props();

  let phase = $state<'loading' | 'gone' | 'locked' | 'offline' | 'ready'>('loading');
  let info = $state<T>();
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function load() {
    try {
      info = await api<T>('GET', base);
      phase = 'ready';
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) phase = 'locked';
      else if (e instanceof ApiError && e.status === 0) phase = 'offline';
      else phase = 'gone';
    }
  }
  // svelte-ignore state_referenced_locally
  load();

  async function unlock(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    error = '';
    try {
      await api('POST', `${base}/unlock`, { password });
      password = '';
      await load();
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) phase = 'gone';
      else error = errorMessage(err);
    }
    busy = false;
  }
</script>

{#if phase === 'ready' && info !== undefined}
  {@render children(info, load)}
{:else if phase === 'locked'}
  <AuthCard title="This link is protected" subtitle="Type the password you were given to continue.">
    <form onsubmit={unlock}>
      <Input label="Password" name="link-password" type="password" autocomplete="off" bind:value={password} {error} required autofocus />
      <Button type="submit" variant="primary" block loading={busy}>Continue</Button>
    </form>
  </AuthCard>
{:else if phase === 'offline'}
  <AuthCard title="Cannot reach the server" subtitle="Check your connection and try again.">
    <Button variant="primary" block onclick={() => location.reload()}>Try again</Button>
  </AuthCard>
{:else if phase === 'gone'}
  <AuthCard title="This link is no longer available" subtitle="It may have expired or been withdrawn. Ask the person who shared it for a new one." />
{/if}

<style>
  form {
    display: grid;
    gap: var(--space-4);
  }
</style>
