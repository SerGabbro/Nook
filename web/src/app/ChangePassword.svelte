<script lang="ts">
  import { ApiError, errorMessage } from '../lib/api';
  import AuthCard from '../lib/components/AuthCard.svelte';
  import Banner from '../lib/components/Banner.svelte';
  import Button from '../lib/components/Button.svelte';
  import Input from '../lib/components/Input.svelte';
  import { changePassword, logout, session } from '../lib/session.svelte';

  // Shown instead of the app while the account still has a temporary password.

  let current = $state('');
  let next = $state('');
  let repeat = $state('');
  let error = $state('');
  let currentError = $state('');
  let nextError = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    error = currentError = nextError = '';
    if (next !== repeat) {
      nextError = 'The two new passwords do not match.';
      return;
    }
    busy = true;
    try {
      await changePassword(current, next);
      session.notice = '';
    } catch (err) {
      if (err instanceof ApiError && err.code === 'wrong_password') currentError = err.message;
      else if (err instanceof ApiError && err.code === 'weak_password') nextError = err.message;
      else error = errorMessage(err);
    } finally {
      busy = false;
    }
  }
</script>

<AuthCard title="Choose a new password" subtitle="Your current password is temporary.">
  <form onsubmit={submit}>
    {#if session.notice}<Banner text={session.notice} />{/if}
    {#if error}<Banner kind="error" text={error} />{/if}
    <!-- Lets password managers attach the new password to the right account. -->
    <input class="hidden" type="text" name="username" autocomplete="username" value={session.user?.username ?? ''} readonly tabindex="-1" aria-hidden="true" />
    <Input label="Temporary password" name="current" type="password" autocomplete="current-password" bind:value={current} error={currentError} required autofocus />
    <Input label="New password" name="new" type="password" autocomplete="new-password" bind:value={next} error={nextError} hint="At least 8 characters." required />
    <Input label="Repeat new password" name="repeat" type="password" autocomplete="new-password" bind:value={repeat} required />
    <Button variant="primary" type="submit" block loading={busy}>{busy ? 'Saving…' : 'Save and continue'}</Button>
    <Button variant="ghost" block onclick={logout}>Sign out</Button>
  </form>
</AuthCard>

<style>
  form {
    display: grid;
    gap: var(--space-4);
  }
  .hidden {
    position: absolute;
    width: 1px;
    height: 1px;
    opacity: 0;
    pointer-events: none;
  }
</style>
