<script>
  import { untrack } from 'svelte';
  import { api } from '../lib/api.js';
  import { budgetDays, estimateRebuild, fmtDuration } from '../lib/format.js';

  let {
    mash = null,
    playlists = [],
    mashTargetIds = [],
    usage = null,
    currentUserId = '',
    onRefreshPlaylists = null,
    onClose,
    onSaved,
  } = $props();

  const initialMash = untrack(() => mash);
  const isEdit = Boolean(initialMash);

  let name = $state(initialMash?.name || '');
  let createTargetPlaylist = $state(!isEdit);
  let targetPlaylistId = $state(initialMash?.targetPlaylistId || '');
  let targetPlaylistName = $state(initialMash?.targetPlaylistName || '');
  let targetPublic = $state(false);
  let syncIntervalSec = $state(initialMash?.syncIntervalSec || 900);
  let dedupeMode = $state(initialMash?.dedupeMode || 'earliest');
  let sortOrder = $state(initialMash?.sortOrder || 'oldest_first');
  let maxAgeDays = $state(initialMash?.maxAgeDays ?? 0);
  let strictAddedOrder = $state(initialMash?.strictAddedOrder ?? false);
  let autoRebuildOnSourceChange = $state(initialMash?.autoRebuildOnSourceChange ?? true);
  let updateDescription = $state(initialMash?.updateDescription ?? false);
  let descriptionTemplate = $state(
    initialMash?.descriptionTemplate || 'Auto-mashed from: {sources} • {count} tracks • Synced {date}',
  );
  let enabled = $state(initialMash?.enabled ?? true);
  let selectedSourceIds = $state(initialMash?.sources?.map((s) => s.sourcePlaylistId) || []);
  let nameManuallyEdited = $state(isEdit);

  let search = $state('');
  let typeFilter = $state('all');
  let spotifyQuery = $state('');
  let searchingSpotify = $state(false);
  let searchResults = $state([]);
  let sortMode = $state('owned');
  let refreshingPlaylists = $state(false);
  let saving = $state(false);
  let previewLoading = $state(false);
  let preview = $state(null);
  let error = $state('');
  let dirty = $state(false);

  // Mash targets can't be sources (they'd feed a mash its own output, with sync-time dates).
  const allTargets = $derived(new Set(mashTargetIds));
  // Another mash's target can't be this mash's target either.
  const otherTargets = $derived(
    new Set(mashTargetIds.filter(id => id !== initialMash?.targetPlaylistId)),
  );

  const effectivePlaylists = $derived.by(() => {
    const base =
      playlists.length > 0
        ? playlists
        : (initialMash?.sources || []).map(s => ({
            id: s.sourcePlaylistId,
            name: s.sourcePlaylistName,
            sourceType: s.sourcePlaylistId?.startsWith('album:')
              ? 'album'
              : 'playlist',
            items: { total: s.trackCount },
            owner: { id: currentUserId, display_name: currentUserId || 'You' },
            collaborative: false,
          }));
    const seen = new Set(base.map(p => p.id));
    const merged = [...base];
    // Sources picked earlier stay visible even if the library list is stale.
    for (const r of searchResults) {
      if (!seen.has(r.id)) {
        seen.add(r.id);
        merged.push(r);
      }
    }
    return merged;
  });

  const hiddenTargets = $derived(
    effectivePlaylists.filter(p => allTargets.has(p.id)).length,
  );

  const estimatedSelectedTracks = $derived(
    selectedSourceIds.reduce((sum, id) => {
      const pl = effectivePlaylists.find(p => p.id === id);
      return sum + (pl ? trackTotal(pl) : 0);
    }, 0)
  );

  async function handleRefreshPlaylists() {
    if (!onRefreshPlaylists) return;
    refreshingPlaylists = true;
    error = '';
    try {
      await onRefreshPlaylists();
    } catch (err) {
      error = err.message;
    } finally {
      refreshingPlaylists = false;
    }
  }

  async function handleSpotifySearch(e) {
    e?.preventDefault();
    const q = spotifyQuery.trim();
    if (!q) {
      searchResults = [];
      return;
    }
    searchingSpotify = true;
    error = '';
    try {
      const res = await api.searchSources(q);
      searchResults = res.results || [];
    } catch (err) {
      error = err.message;
    } finally {
      searchingSpotify = false;
    }
  }

  function isAlbum(pl) {
    return pl.sourceType === 'album' || pl.id?.startsWith('album:');
  }

  function trackTotal(pl) {
    return pl.items?.total ?? pl.tracks?.total ?? 0;
  }

  function isOwnedOrCollab(pl) {
    if (isAlbum(pl)) return false;
    return pl.collaborative || (currentUserId && pl.owner?.id === currentUserId);
  }

  const typeCounts = $derived.by(() => {
    let owned = 0;
    let followed = 0;
    let albums = 0;
    for (const p of effectivePlaylists) {
      if (allTargets.has(p.id)) continue;
      if (isAlbum(p)) albums++;
      else if (isOwnedOrCollab(p)) owned++;
      else followed++;
    }
    return { all: owned + followed + albums, owned, followed, albums };
  });

  const filteredPlaylists = $derived.by(() => {
    const q = search.trim().toLowerCase();
    const list = effectivePlaylists.filter(p => {
      if (allTargets.has(p.id)) return false;
      if (typeFilter === 'owned' && !isOwnedOrCollab(p)) return false;
      if (typeFilter === 'followed' && (isAlbum(p) || isOwnedOrCollab(p)))
        return false;
      if (typeFilter === 'albums' && !isAlbum(p)) return false;
      if (!q) return true;
      return (
        p.name.toLowerCase().includes(q) ||
        (p.owner?.display_name || '').toLowerCase().includes(q)
      );
    });
    if (sortMode === 'spotify') return list;
    return [...list].sort((a, b) => {
      if (sortMode === 'owned') {
        const ao = isOwnedOrCollab(a) ? 0 : 1;
        const bo = isOwnedOrCollab(b) ? 0 : 1;
        if (ao !== bo) return ao - bo;
        return 0;
      }
      if (sortMode === 'name') {
        return a.name.localeCompare(b.name);
      }
      if (sortMode === 'tracks') {
        return trackTotal(b) - trackTotal(a);
      }
      return 0;
    });
  });

  function toggleSource(pl) {
    const exists = selectedSourceIds.includes(pl.id);
    if (exists) {
      selectedSourceIds = selectedSourceIds.filter((id) => id !== pl.id);
    } else {
      selectedSourceIds = [...selectedSourceIds, pl.id];
    }
    dirty = true;
    syncAutoName();
    preview = null;
  }

  function syncAutoName() {
    if (!nameManuallyEdited && !isEdit) {
      const names = selectedSourceIds
        .map(id => effectivePlaylists.find(p => p.id === id)?.name)
        .filter(Boolean);
      name = names.length > 3 ? `${names.slice(0, 2).join('-')}+${names.length - 2}` : names.join('-');
      if (createTargetPlaylist) {
        targetPlaylistName = name;
      }
    }
  }

  function selectAllVisible() {
    const visibleIds = filteredPlaylists.map((p) => p.id);
    const set = new Set([...selectedSourceIds, ...visibleIds]);
    selectedSourceIds = [...set];
    dirty = true;
    syncAutoName();
    preview = null;
  }

  function clearSelected() {
    selectedSourceIds = [];
    dirty = true;
    syncAutoName();
    preview = null;
  }

  async function runPreview() {
    if (selectedSourceIds.length === 0) return;
    error = '';
    previewLoading = true;
    try {
      preview = await api.previewMash({
        sourcePlaylistIds: selectedSourceIds,
        dedupeMode,
        sortOrder,
        maxAgeDays: Number(maxAgeDays) || 0,
      });
    } catch (err) {
      error = err.message;
    } finally {
      previewLoading = false;
    }
  }

  const strictCost = $derived(estimateRebuild(estimatedSelectedTracks, true));
  const strictDays = $derived(budgetDays(strictCost.requests, usage));

  function requestClose() {
    if (dirty && !saving && !confirm('Discard your changes to this mash?')) return;
    onClose();
  }

  async function handleSubmit(e) {
    e.preventDefault();
    error = '';
    if (selectedSourceIds.length === 0) {
      error = 'Select at least one source playlist.';
      return;
    }
    saving = true;
    try {
      const sources = selectedSourceIds.map((id) => ({
        sourcePlaylistId: id,
        sourcePlaylistName: effectivePlaylists.find((p) => p.id === id)?.name || id,
      }));
      const targetPl = effectivePlaylists.find((p) => p.id === targetPlaylistId);
      const payload = {
        name: name.trim(),
        createTargetPlaylist: isEdit ? false : createTargetPlaylist,
        targetPlaylistId: createTargetPlaylist ? '' : targetPlaylistId,
        targetPlaylistName: createTargetPlaylist
          ? (targetPlaylistName.trim() || name.trim())
          : (targetPl?.name || targetPlaylistName),
        targetPublic,
        syncIntervalSec: Number(syncIntervalSec),
        dedupeMode,
        sortOrder,
        maxAgeDays: Number(maxAgeDays) || 0,
        strictAddedOrder,
        autoRebuildOnSourceChange,
        updateDescription,
        descriptionTemplate,
        enabled,
        sources,
        syncImmediately: !isEdit,
      };
      if (isEdit) {
        await api.updateMash(mash.id, payload);
      } else {
        await api.createMash(payload);
      }
      await onSaved();
      onClose();
    } catch (err) {
      error = err.message;
    } finally {
      saving = false;
    }
  }
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && requestClose()} />

<div class="backdrop">
  <button type="button" class="backdrop-close" aria-label="Close modal" onclick={requestClose}></button>
  <div class="modal" role="dialog" aria-modal="true">
    <div class="modal-header">
      <h2>{isEdit ? `Edit "${mash.name}"` : 'Create Playlist Mash'}</h2>
      <button class="icon-btn" type="button" onclick={requestClose} aria-label="Close">✕</button>
    </div>

    {#if error}
      <div class="alert error">{error}</div>
    {/if}

    <form class="modal-body" onsubmit={handleSubmit} oninput={() => (dirty = true)} onchange={() => (dirty = true)}>
      <div class="two-col">
        <div class="col playlists-col">
          <div class="section-header">
            <span class="section-label">Source Playlists &amp; Albums ({selectedSourceIds.length} selected)</span>
            <div class="bulk-actions">
              <button class="link-btn" type="button" onclick={selectAllVisible}>
                Select all ({filteredPlaylists.length})
              </button>
              {#if selectedSourceIds.length > 0}
                <span class="sep">·</span>
                <button class="link-btn" type="button" onclick={clearSelected}>
                  Clear
                </button>
              {/if}
            </div>
          </div>
          <div class="filter-bar">
            <input
              class="search-input"
              type="search"
              bind:value={search}
              placeholder="Filter library playlists &amp; albums..."
            />
            <select class="sort-select" bind:value={sortMode} title="Sort sources">
              <option value="owned">Owned first</option>
              <option value="name">Name (A–Z)</option>
              <option value="tracks">Most tracks</option>
              <option value="spotify">Spotify order</option>
            </select>
            {#if onRefreshPlaylists}
              <button
                type="button"
                class="refresh-btn"
                title="Refresh playlists &amp; saved albums from Spotify"
                disabled={refreshingPlaylists}
                onclick={handleRefreshPlaylists}
              >
                {refreshingPlaylists ? '…' : '↻'}
              </button>
            {/if}
          </div>
          <div class="spotify-search-bar">
            <input
              class="search-input"
              type="search"
              bind:value={spotifyQuery}
              placeholder="Search Spotify catalog for any album or playlist..."
              onkeydown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  handleSpotifySearch();
                }
              }}
            />
            <button
              type="button"
              class="btn secondary small-btn"
              disabled={searchingSpotify || !spotifyQuery.trim()}
              onclick={handleSpotifySearch}
            >
              {searchingSpotify ? 'Searching…' : 'Search'}
            </button>
          </div>
          <div class="type-pills">
            <button
              type="button"
              class="pill"
              class:active={typeFilter === 'all'}
              onclick={() => (typeFilter = 'all')}
            >
              All ({typeCounts.all})
            </button>
            <button
              type="button"
              class="pill"
              class:active={typeFilter === 'owned'}
              onclick={() => (typeFilter = 'owned')}
            >
              Owned ({typeCounts.owned})
            </button>
            <button
              type="button"
              class="pill"
              class:active={typeFilter === 'followed'}
              onclick={() => (typeFilter = 'followed')}
            >
              Followed ({typeCounts.followed})
            </button>
            <button
              type="button"
              class="pill"
              class:active={typeFilter === 'albums'}
              onclick={() => (typeFilter = 'albums')}
            >
              Albums ({typeCounts.albums})
            </button>
          </div>
          {#if hiddenTargets > 0}
            <p class="hint-line">
              {hiddenTargets} mash target playlist{hiddenTargets > 1 ? 's are' : ' is'} hidden. To include a mash's tracks, pick its sources.
            </p>
          {/if}
          <div class="playlist-list">
            {#each filteredPlaylists as pl (pl.id)}
              {@const checked = selectedSourceIds.includes(pl.id)}
              <label class="pl-row" class:selected={checked}>
                <input
                  type="checkbox"
                  checked={checked}
                  onchange={() => toggleSource(pl)}
                />
                <div class="pl-info">
                  <span class="pl-name">
                    {pl.name}
                    {#if isAlbum(pl)}
                      <span class="type-badge album">Album</span>
                    {/if}
                  </span>
                  <span class="pl-meta">
                    {trackTotal(pl)} tracks · {pl.owner?.display_name || pl.owner?.id}
                    {#if !isAlbum(pl) && !isOwnedOrCollab(pl)} · <span class="followed-tag">Followed</span>{/if}
                  </span>
                </div>
              </label>
            {/each}
          </div>
        </div>

        <div class="col settings-col">
          <label class="field">
            <span>Mash Name</span>
            <input
              type="text"
              bind:value={name}
              oninput={() => (nameManuallyEdited = true)}
              placeholder="e.g. metal-rap"
              required
            />
          </label>

          {#if !isEdit}
            <div class="radio-group">
              <label class="radio-opt">
                <input type="radio" bind:group={createTargetPlaylist} value={true} />
                <span>Create new Spotify playlist</span>
              </label>
              <label class="radio-opt">
                <input type="radio" bind:group={createTargetPlaylist} value={false} />
                <span>Use existing playlist</span>
              </label>
            </div>
          {/if}

          {#if createTargetPlaylist && !isEdit}
            <label class="field">
              <span>New Playlist Name on Spotify</span>
              <input
                type="text"
                bind:value={targetPlaylistName}
                placeholder={name || 'metal-rap'}
              />
            </label>
            <label class="check-row">
              <input type="checkbox" bind:checked={targetPublic} />
              <span>Make new playlist public</span>
            </label>
          {:else}
            <label class="field">
              <span>Target Spotify Playlist</span>
              <select bind:value={targetPlaylistId} required>
                <option value="" disabled>Select a playlist...</option>
                {#if targetPlaylistId && !effectivePlaylists.some(p => p.id === targetPlaylistId)}
                  <option value={targetPlaylistId}>{targetPlaylistName || targetPlaylistId}</option>
                {/if}
                {#each effectivePlaylists as pl (pl.id)}
                  {#if !selectedSourceIds.includes(pl.id) && isOwnedOrCollab(pl) && !otherTargets.has(pl.id)}
                    <option value={pl.id}>{pl.name} ({trackTotal(pl)} tracks)</option>
                  {/if}
                {/each}
              </select>
            </label>
          {/if}

          <div class="inline-fields">
            <label class="field">
              <span>Sync Interval</span>
              <select bind:value={syncIntervalSec}>
                <option value={60}>Every 1 minute</option>
                <option value={300}>Every 5 minutes</option>
                <option value={900}>Every 15 minutes</option>
                <option value={1800}>Every 30 minutes</option>
                <option value={3600}>Every 1 hour</option>
                <option value={21600}>Every 6 hours</option>
                <option value={86400}>Every 24 hours</option>
              </select>
            </label>

            <label class="field">
              <span>Duplicate Track Date</span>
              <select bind:value={dedupeMode}>
                <option value="earliest">Keep earliest added date</option>
                <option value="latest">Keep latest added date</option>
              </select>
            </label>
          </div>

          <div class="inline-fields">
            <label class="field">
              <span>Sort Direction</span>
              <select bind:value={sortOrder}>
                <option value="oldest_first">Oldest → Newest (Added date)</option>
                <option value="newest_first">Newest → Oldest (Added date)</option>
              </select>
            </label>

            <label class="field">
              <span>Max Track Age (days, 0 = all)</span>
              <input type="number" min="0" max="3650" bind:value={maxAgeDays} />
            </label>
          </div>

          <label class="check-row">
            <input type="checkbox" bind:checked={autoRebuildOnSourceChange} />
            <span>Rebuild in order when I add or remove sources in this mash (otherwise a new source's tracks are inserted without a full rebuild)</span>
          </label>

          <label class="check-row" title="Adds tracks one at a time so each gets its own Date added timestamp in Spotify">
            <input type="checkbox" bind:checked={strictAddedOrder} />
            <span>Strict Date added order: one track per request, so sorting by Date added in Spotify matches the merged order</span>
          </label>

          {#if strictAddedOrder && estimatedSelectedTracks > 0}
            <div class="strict-warn">
              A full strict rebuild of ~{estimatedSelectedTracks} tracks takes about
              <strong>{strictCost.requests} requests</strong> and <strong>{fmtDuration(strictCost.seconds)}</strong>.
              {#if strictDays > 0}
                At your daily budget that spreads over about <strong>{strictDays} days</strong>.
              {/if}
              It runs in chunks, keeps its progress if interrupted, and pauses when the budget runs out.
              Later syncs only add the new tracks.
              Without strict mode the rebuild needs ~{Math.max(1, Math.ceil(estimatedSelectedTracks / 100))} requests and Custom order is still correct.
            </div>
          {/if}

          <label class="check-row">
            <input type="checkbox" bind:checked={updateDescription} />
            <span>Auto-update Spotify playlist description on sync</span>
          </label>

          {#if updateDescription}
            <label class="field">
              <span>Description Template (<code>{'{sources}'}</code>, <code>{'{count}'}</code>, <code>{'{date}'}</code>, <code>{'{name}'}</code>)</span>
              <input
                type="text"
                maxlength="300"
                bind:value={descriptionTemplate}
                placeholder="Auto-mashed from: {'{sources}'} • {'{count}'} tracks • Synced {'{date}'}"
              />
            </label>
          {/if}

          <div class="preview-bar">
            <button
              class="btn secondary"
              type="button"
              disabled={selectedSourceIds.length === 0 || previewLoading}
              onclick={runPreview}
            >
              {previewLoading ? 'Calculating...' : 'Preview Merged Order'}
            </button>
          </div>

          {#if preview}
            <div class="preview-box">
              <div class="preview-stats">
                <span><strong>{preview.totalTracks}</strong> tracks</span>
                <span><strong>{preview.duplicateCount}</strong> duplicates merged</span>
                {#if preview.skippedLocal > 0}
                  <span class="warn">{preview.skippedLocal} local skipped</span>
                {/if}
              </div>
              <div class="preview-list">
                {#each preview.tracks.slice(0, 30) as t, idx}
                  <div class="preview-item">
                    <span class="pos">{idx + 1}.</span>
                    <span class="title">{t.trackName} - <small>{t.artistName}</small></span>
                    <span class="date">{t.originalAddedAt?.slice(0, 10)}</span>
                  </div>
                {/each}
                {#if preview.tracks.length > 30}
                  <div class="preview-more">+{preview.tracks.length - 30} more tracks…</div>
                {/if}
              </div>
            </div>
          {/if}
        </div>
      </div>

      <div class="modal-footer">
        <button class="btn secondary" type="button" onclick={requestClose}>Cancel</button>
        <button class="btn primary" type="submit" disabled={saving}>
          {saving ? 'Saving...' : isEdit ? 'Save Changes' : 'Create & Sync Mash'}
        </button>
      </div>
    </form>
  </div>
</div>

<style>
  .hint-line {
    margin: 0;
    font-size: 12px;
    color: var(--text-muted);
  }

  .backdrop {
    position: fixed;
    inset: 0;
    background: rgba(0, 0, 0, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 20px;
    z-index: 50;
  }

  .backdrop-close {
    position: absolute;
    inset: 0;
    background: transparent;
    border: none;
    padding: 0;
    cursor: default;
  }

  .modal {
    position: relative;
    z-index: 1;
    width: 100%;
    max-width: 1120px;
    height: 88vh;
    max-height: 92vh;
    background: var(--bg-surface);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-card);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 16px 20px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .modal-header h2 {
    margin: 0;
    font-size: 18px;
  }

  .icon-btn {
    background: transparent;
    border: none;
    color: var(--text-secondary);
    font-size: 16px;
    padding: 4px 8px;
    border-radius: var(--radius-sm);
  }

  .icon-btn:hover {
    background: var(--bg-hover);
    color: var(--text-primary);
  }

  .modal-body {
    padding: 18px 20px;
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .two-col {
    display: grid;
    grid-template-columns: 1.15fr 0.85fr;
    gap: 20px;
    flex: 1;
    min-height: 0;
  }

  @media (max-width: 820px) {
    .modal {
      height: auto;
    }
    .modal-body {
      overflow-y: auto;
    }
    .two-col {
      grid-template-columns: 1fr;
    }
  }

  .col {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-width: 0;
    min-height: 0;
  }

  .settings-col {
    overflow-y: auto;
    padding-right: 4px;
  }

  .section-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .bulk-actions {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 12px;
  }

  .sep {
    color: var(--text-muted);
  }

  .link-btn {
    background: transparent;
    border: none;
    padding: 2px 4px;
    color: var(--accent);
    font-weight: 600;
    font-size: 12px;
  }

  .link-btn:hover {
    text-decoration: underline;
  }

  .section-label {
    font-size: 12px;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--text-secondary);
  }

  .filter-bar {
    display: grid;
    grid-template-columns: 1fr auto auto;
    gap: 8px;
  }

  .spotify-search-bar {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 8px;
  }

  .small-btn {
    padding: 7px 14px;
    border-radius: var(--radius-sm);
    font-size: 13px;
  }

  .type-pills {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .pill {
    background: var(--bg-base);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-pill);
    padding: 4px 10px;
    font-size: 12px;
    color: var(--text-secondary);
  }

  .pill:hover {
    background: var(--bg-hover);
    color: var(--text-primary);
  }

  .pill.active {
    background: var(--accent-dim);
    border-color: rgba(29, 185, 84, 0.4);
    color: var(--accent);
    font-weight: 600;
  }

  .type-badge.album {
    display: inline-block;
    margin-left: 6px;
    padding: 1px 6px;
    font-size: 10px;
    font-weight: 700;
    text-transform: uppercase;
    border-radius: var(--radius-pill);
    background: var(--info-dim);
    color: var(--info);
    vertical-align: middle;
  }

  .refresh-btn {
    background: var(--bg-base);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    padding: 0 11px;
    color: var(--text-secondary);
    font-size: 15px;
  }

  .refresh-btn:hover:not(:disabled) {
    background: var(--bg-hover);
    color: var(--text-primary);
  }

  .strict-warn {
    background: var(--warning-dim);
    border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fde68a;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    font-size: 12px;
    line-height: 1.4;
  }

  .sort-select {
    background: var(--bg-base);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    outline: none;
  }

  .followed-tag {
    color: var(--warning);
  }

  .search-input, .field input, .field select {
    background: var(--bg-base);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    outline: none;
    width: 100%;
  }

  .search-input:focus, .field input:focus, .field select:focus {
    border-color: var(--accent);
  }

  .playlist-list {
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-md);
    background: var(--bg-base);
    flex: 1;
    min-height: 220px;
    overflow-y: auto;
  }

  .pl-row {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 9px 12px;
    border-bottom: 1px solid var(--border-subtle);
    cursor: pointer;
  }

  .pl-row:last-child {
    border-bottom: none;
  }

  .pl-row:hover {
    background: var(--bg-hover);
  }

  .pl-row.selected {
    background: var(--accent-dim);
  }

  .pl-info {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .pl-name {
    font-weight: 600;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .pl-meta {
    font-size: 12px;
    color: var(--text-secondary);
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field span {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-secondary);
  }

  .inline-fields {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 10px;
  }

  .radio-group {
    display: flex;
    gap: 14px;
    flex-wrap: wrap;
  }

  .radio-opt, .check-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
    color: var(--text-secondary);
    cursor: pointer;
  }

  .preview-box {
    background: var(--bg-base);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-md);
    padding: 10px 12px;
  }

  .preview-stats {
    display: flex;
    gap: 14px;
    font-size: 12px;
    margin-bottom: 8px;
    color: var(--text-secondary);
  }

  .preview-stats .warn {
    color: var(--warning);
  }

  .preview-list {
    max-height: 150px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .preview-item {
    display: grid;
    grid-template-columns: 28px 1fr auto;
    gap: 8px;
    font-size: 12px;
    align-items: center;
  }

  .preview-item .pos {
    color: var(--text-muted);
    font-family: var(--font-mono);
  }

  .preview-item .title {
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .preview-item small {
    color: var(--text-secondary);
  }

  .preview-item .date {
    color: var(--text-muted);
    font-family: var(--font-mono);
    font-size: 11px;
  }

  .preview-more {
    font-size: 12px;
    color: var(--text-muted);
    padding-top: 4px;
  }

  .modal-footer {
    display: flex;
    justify-content: flex-end;
    gap: 10px;
    padding-top: 12px;
    border-top: 1px solid var(--border-subtle);
  }

  .btn {
    border: none;
    border-radius: var(--radius-pill);
    padding: 9px 18px;
    font-weight: 600;
  }

  .btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .btn.primary {
    background: var(--accent);
    color: #05130a;
  }

  .btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
  }

  .btn.secondary {
    background: var(--bg-hover);
    color: var(--text-primary);
    border: 1px solid var(--border-strong);
  }

  .alert.error {
    margin: 12px 20px 0;
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    background: var(--danger-dim);
    color: #fca5a5;
    border: 1px solid rgba(239, 68, 68, 0.35);
    font-size: 13px;
  }
</style>
