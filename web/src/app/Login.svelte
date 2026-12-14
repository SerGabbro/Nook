<script lang="ts">
  import { errorMessage } from '../lib/api';
  import { APP_NAME } from '../lib/brand';
  import AuthCard from '../lib/components/AuthCard.svelte';
  import Banner from '../lib/components/Banner.svelte';
  import Button from '../lib/components/Button.svelte';
  import Input from '../lib/components/Input.svelte';
  import { login } from '../lib/session.svelte';

  let username = $state('');
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    error = '';
    try {
      await login(username, password);
    } catch (err) {
      error = errorMessage(err);
      password = '';
    } finally {
      busy = false;
    }
  }
</script>

<AuthCard title="Sign in to {APP_NAME}" subtitle={location.host}>
  <form onsubmit={submit}>
    {#if error}<Banner kind="error" text={error} />{/if}
    <Input label="Username" name="username" autocomplete="username" bind:value={username} required autofocus />
    <Input label="Password" name="password" type="password" autocomplete="current-password" bind:value={password} required />
    <Button variant="primary" type="submit" block loading={busy}>{busy ? 'Signing in…' : 'Sign in'}</Button>
  </form>
  <p class="help">Accounts are created by your administrator.</p>
</AuthCard>

<style>
  form {
    display: grid;
    gap: var(--space-4);
  }
  .help {
    margin: var(--space-5) 0 0;
    color: var(--muted);
    font-size: 12px;
    text-align: center;
  }
</style>
