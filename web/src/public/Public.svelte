<script lang="ts">
  import AuthCard from '../lib/components/AuthCard.svelte';
  import ReceivePage from './ReceivePage.svelte';
  import SendPage from './SendPage.svelte';

  // The public build has two pages and no router: the address decides.
  const m = /^\/(t|r)\/([^/]+)\/?$/.exec(location.pathname);
  const kind = m?.[1];
  const token = m?.[2] ?? '';
</script>

{#if kind === 't'}
  <SendPage {token} />
{:else if kind === 'r'}
  <ReceivePage {token} />
{:else}
  <AuthCard title="This link is no longer available" />
{/if}
