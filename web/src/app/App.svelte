<script lang="ts">
  import AuthCard from '../lib/components/AuthCard.svelte';
  import Button from '../lib/components/Button.svelte';
  import { loadSession, session } from '../lib/session.svelte';
  import ChangePassword from './ChangePassword.svelte';
  import Login from './Login.svelte';
  import Shell from './Shell.svelte';

  loadSession();
</script>

{#if session.status === 'loading'}
  <!-- Nothing for a moment: the answer arrives in milliseconds on a tailnet,
       and a flash of the login form would be worse than a blank frame. -->
{:else if session.status === 'unreachable'}
  <AuthCard title="Cannot reach the server" subtitle="Check that you are connected to your Tailscale network.">
    <Button variant="primary" block onclick={() => location.reload()}>Try again</Button>
  </AuthCard>
{:else if !session.user}
  <Login />
{:else if session.user.mustChangePassword}
  <ChangePassword />
{:else}
  <Shell user={session.user} />
{/if}
