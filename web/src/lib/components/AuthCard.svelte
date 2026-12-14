<script lang="ts">
  import type { Snippet } from 'svelte';
  import Logo from './Logo.svelte';

  // The centered card used by the signed-out pages (login, forced password
  // change) and, a little wider, by the public transfer pages.
  let {
    title,
    subtitle = '',
    wide = false,
    children,
  }: { title: string; subtitle?: string; wide?: boolean; children?: Snippet } = $props();
</script>

<main>
  <div class="card" class:wide>
    <header>
      <Logo size={52} />
      <h1>{title}</h1>
      {#if subtitle}<p>{subtitle}</p>{/if}
    </header>
    {@render children?.()}
  </div>
</main>

<style>
  main {
    min-height: 100vh;
    min-height: 100dvh;
    display: grid;
    place-items: center;
    padding: var(--space-6) var(--space-4);
    /* A faint glow of the logo's colours behind the card. */
    background:
      radial-gradient(60% 50% at 50% 0%, color-mix(in srgb, var(--brand-a) 12%, transparent), transparent 70%),
      radial-gradient(40% 40% at 80% 100%, color-mix(in srgb, var(--brand-b) 9%, transparent), transparent 70%);
  }
  .card {
    width: 100%;
    max-width: 380px;
    padding: var(--space-8);
    border: 1px solid var(--border);
    border-radius: var(--radius-xl);
    background: var(--surface);
    box-shadow: var(--shadow-float);
  }
  .wide {
    max-width: 520px;
  }
  header {
    display: grid;
    justify-items: center;
    gap: var(--space-1);
    text-align: center;
  }
  header:not(:last-child) {
    margin-bottom: var(--space-6);
  }
  h1 {
    margin: var(--space-4) 0 0;
    font-size: 21px;
    font-weight: 680;
    letter-spacing: -0.025em;
  }
  p {
    margin: 0;
    color: var(--muted);
    white-space: pre-line;
  }
  @media (max-width: 767px) {
    .card {
      padding: var(--space-6);
    }
  }
</style>
