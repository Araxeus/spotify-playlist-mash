<script>
  import { onMount } from 'svelte';
  import { api } from '../lib/api.js';
  import { budgetDays, estimateRebuild, fmtDuration } from '../lib/format.js';

  let { mash, rebuild = false, usage = null, onClose, onConfirm } = $props();

  let loading = $state(true);
  let error = $state('');
  let result = $state(null);
  let starting = $state(false);

  // Before the first full sync, the sources' counts are the best size guess.
  const knownSize = $derived(
    Math.max(
      mash.trackCount || 0,
      (mash.sources || []).reduce((n, s) => n + (s.trackCount || 0), 0),
    ),
  );
  const rough = $derived(estimateRebuild(knownSize, mash.strictAddedOrder));
  const unknownCost = $derived(!result && knownSize === 0);
  const requests = $derived(result ? result.estimatedRequests : rough.requests);
  const seconds = $derived(result ? result.estimatedSeconds : rough.seconds);
  const days = $derived(unknownCost ? 0 : budgetDays(requests, usage));

  onMount(async () => {
    try {
      result = await api.dryRun(mash.id, rebuild);
    } catch (err) {
      error = err.message;
    } finally {
      loading = false;
    }
  });

  async function confirm() {
    starting = true;
    try {
      await onConfirm();
      onClose();
    } catch (err) {
      error = err.message;
    } finally {
      starting = false;
    }
  }

  const planLabel = {
    noop: 'No changes needed',
    incremental: 'Incremental update',
    rebuild: 'Rebuild',
  };
</script>

<svelte:window onkeydown={e => e.key === 'Escape' && onClose()} />

<div class="backdrop">
  <button type="button" class="backdrop-close" aria-label="Close" onclick={onClose}></button>
  <div class="modal" role="dialog" aria-modal="true">
    <div class="modal-header">
      <h2>{rebuild ? 'Rebuild' : 'Preview changes'}: {mash.name}</h2>
      <button class="icon-btn" type="button" onclick={onClose} aria-label="Close">✕</button>
    </div>

    <div class="modal-body">
      {#if error}
        <div class="alert error">
          Could not compute the exact plan: {error}
          {#if rebuild && !unknownCost}<br />The estimate below uses the last known track count.{/if}
        </div>
      {/if}

      {#if loading}
        <p class="muted">Comparing sources with the target playlist…</p>
      {:else if result}
        <div class="plan-head">
          <span class="plan-pill {result.plan}">{planLabel[result.plan] || result.plan}</span>
          {#if result.reason}<span class="muted">{result.reason}</span>{/if}
        </div>
        <div class="stats">
          <div><strong>{result.totalTracks}</strong><span>tracks wanted</span></div>
          <div><strong>{result.currentTracks}</strong><span>in playlist now</span></div>
          <div><strong class="add">+{result.toAdd.length}</strong><span>to add</span></div>
          <div><strong class="rem">−{result.toRemove.length}</strong><span>to remove</span></div>
          {#if result.strict && result.plan === 'rebuild'}
            <div><strong>{result.alreadyInPlace}</strong><span>already in place</span></div>
          {/if}
        </div>
      {/if}

      {#if !loading && (result?.plan !== 'noop' || rebuild)}
        <div class="cost" class:warn={days > 0 || seconds > 600}>
          {#if unknownCost}
            <div>The cost is unknown until Spotify can be reached, because this mash has never finished a sync.</div>
          {:else}
          <div>
            <strong>≈ {requests}</strong> Spotify API requests
            {#if seconds > 0}· about <strong>{fmtDuration(seconds)}</strong> of one-by-one adds{/if}
          </div>
          {/if}
          {#if usage?.dailyBudget}
            <div class="muted">
              Budget: {usage.last24h} / {usage.dailyBudget} used in the last 24h.
              {#if days > 0}
                This needs about {days} budget window{days > 1 ? 's' : ''}. It pauses when the budget runs out and resumes on its own.
              {/if}
            </div>
          {/if}
          {#if mash.strictAddedOrder && result?.runs > 1}
            <div class="muted">Runs in {result.runs} chunks so other mashes still get a turn. Progress is kept between chunks.</div>
          {/if}
        </div>
      {/if}

      {#if result && (result.toAdd.length > 0 || result.toRemove.length > 0)}
        <div class="lists">
          {#if result.toAdd.length > 0}
            <div class="list">
              <h3>To add ({result.toAdd.length})</h3>
              {#each result.toAdd.slice(0, 100) as t (t.trackUri)}
                <div class="row add-row">
                  <span class="pos">#{t.position + 1}</span>
                  <span class="title">{t.trackName || t.trackUri} <small>{t.artistName}</small></span>
                </div>
              {/each}
              {#if result.toAdd.length > 100}<div class="muted">+{result.toAdd.length - 100} more</div>{/if}
            </div>
          {/if}
          {#if result.toRemove.length > 0}
            <div class="list">
              <h3>To remove ({result.toRemove.length})</h3>
              {#each result.toRemove.slice(0, 100) as t}
                <div class="row rem-row">
                  <span class="title">{t.trackName || t.trackUri} <small>{t.artistName}</small></span>
                </div>
              {/each}
              {#if result.toRemove.length > 100}<div class="muted">+{result.toRemove.length - 100} more</div>{/if}
            </div>
          {/if}
        </div>
      {/if}
    </div>

    <div class="modal-footer">
      <button class="btn secondary" type="button" onclick={onClose}>Close</button>
      {#if rebuild || (result && result.plan !== 'noop')}
        <button class="btn primary" type="button" disabled={loading || starting} onclick={confirm}>
          {starting ? 'Queuing…' : rebuild ? 'Start rebuild' : 'Sync now'}
        </button>
      {/if}
    </div>
  </div>
</div>

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    background: rgba(0, 0, 0, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 20px;
    z-index: 60;
  }

  .backdrop-close {
    position: absolute;
    inset: 0;
    background: transparent;
    border: none;
    cursor: default;
  }

  .modal {
    position: relative;
    z-index: 1;
    width: 100%;
    max-width: 720px;
    max-height: 88vh;
    background: var(--bg-surface);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-card);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .modal-header,
  .modal-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 14px 20px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .modal-footer {
    justify-content: flex-end;
    gap: 8px;
    border-bottom: none;
    border-top: 1px solid var(--border-subtle);
  }

  .modal-header h2 {
    margin: 0;
    font-size: 17px;
  }

  .modal-body {
    padding: 16px 20px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .icon-btn {
    background: transparent;
    border: none;
    color: var(--text-secondary);
    font-size: 16px;
    padding: 4px 8px;
  }

  .muted {
    color: var(--text-muted);
    font-size: 12px;
    margin: 0;
  }

  .plan-head {
    display: flex;
    gap: 10px;
    align-items: center;
    flex-wrap: wrap;
  }

  .plan-pill {
    font-size: 12px;
    font-weight: 700;
    padding: 3px 10px;
    border-radius: var(--radius-pill);
    background: var(--accent-dim);
    color: var(--accent);
  }

  .plan-pill.rebuild {
    background: var(--warning-dim);
    color: #fde68a;
  }

  .stats {
    display: flex;
    gap: 18px;
    flex-wrap: wrap;
  }

  .stats div {
    display: flex;
    flex-direction: column;
  }

  .stats strong {
    font-size: 20px;
  }

  .stats span {
    font-size: 11px;
    color: var(--text-muted);
  }

  .add {
    color: var(--accent);
  }

  .rem {
    color: #f87171;
  }

  .cost {
    background: var(--info-dim);
    border: 1px solid rgba(56, 189, 248, 0.35);
    color: #bae6fd;
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    font-size: 13px;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .cost.warn {
    background: var(--warning-dim);
    border-color: rgba(245, 158, 11, 0.35);
    color: #fde68a;
  }

  .lists {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
    gap: 14px;
  }

  .list h3 {
    margin: 0 0 6px;
    font-size: 13px;
  }

  .row {
    display: flex;
    gap: 8px;
    font-size: 12px;
    padding: 3px 0;
    border-bottom: 1px solid var(--border-subtle);
  }

  .pos {
    color: var(--text-muted);
    font-family: var(--font-mono);
    min-width: 42px;
  }

  .title small {
    color: var(--text-muted);
  }

  .alert.error {
    background: var(--danger-dim);
    color: #fca5a5;
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    font-size: 13px;
  }

  .btn {
    border: none;
    border-radius: var(--radius-pill);
    padding: 9px 16px;
    font-weight: 600;
  }

  .btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .btn.primary {
    background: var(--accent);
    color: #041208;
  }

  .btn.secondary {
    background: var(--bg-elevated);
    color: var(--text-primary);
    border: 1px solid var(--border-strong);
  }
</style>
