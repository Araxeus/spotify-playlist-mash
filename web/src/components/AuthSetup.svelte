<script>
  import { untrack } from 'svelte';
  import { api } from '../lib/api.js';

  let { auth, onUpdated } = $props();

  let clientId = $state(untrack(() => auth.clientId || ''));
  let clientSecret = $state('');
  let redirectUri = $state(untrack(() => auth.redirectUri || 'http://127.0.0.1:8080/api/auth/callback'));
  let callbackUrl = $state('');
  let saving = $state(false);
  let connecting = $state(false);
  let submittingCallback = $state(false);
  let showManualBox = $state(false);
  let importing = $state(false);
  let fileInput = $state(null);
  let error = $state('');
  let notice = $state('');

  $effect(() => {
    if (auth.clientId && !clientId) clientId = auth.clientId;
    if (auth.redirectUri && !redirectUri) redirectUri = auth.redirectUri;
  });

  async function saveCreds(e) {
    e.preventDefault();
    error = '';
    notice = '';
    saving = true;
    try {
      await api.saveCredentials({ clientId, clientSecret, redirectUri });
      notice = 'Credentials saved.';
      clientSecret = '';
      await onUpdated();
    } catch (err) {
      error = err.message;
    } finally {
      saving = false;
    }
  }

  async function startOAuth() {
    error = '';
    notice = '';
    connecting = true;
    try {
      const { url } = await api.getAuthUrl();
      showManualBox = true;
      window.open(url, '_blank', 'noopener');
    } catch (err) {
      error = err.message;
    } finally {
      connecting = false;
    }
  }

  async function submitManualCallback(e) {
    e.preventDefault();
    error = '';
    notice = '';
    submittingCallback = true;
    try {
      await api.manualCallback(callbackUrl);
      callbackUrl = '';
      showManualBox = false;
      await onUpdated();
    } catch (err) {
      error = err.message;
    } finally {
      submittingCallback = false;
    }
  }

  async function handleImportBackup(e) {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    error = '';
    notice = '';
    importing = true;
    try {
      await api.importBackup(file);
      await onUpdated();
    } catch (err) {
      error = err.message;
    } finally {
      importing = false;
    }
  }
</script>

<section class="setup-card">
  <div class="setup-header">
    <div>
      <h2>Connect Your Spotify Account</h2>
      <p class="subtitle">
        One-time setup to authorize playlist reading &amp; editing. Tokens refresh automatically in SQLite.
      </p>
    </div>
  </div>

  {#if error}
    <div class="alert error">{error}</div>
  {/if}
  {#if notice}
    <div class="alert success">{notice}</div>
  {/if}

  <div class="steps-grid">
    <form class="step-box" onsubmit={saveCreds}>
      <div class="step-title">
        <span class="step-num">1</span>
        <h3>Spotify App Credentials</h3>
      </div>
      <p class="hint">
        In the <a href="https://developer.spotify.com/dashboard" target="_blank" rel="noreferrer">Spotify Developer Dashboard</a>,
        create an app and add this exact Redirect URI:
      </p>
      <code class="redir-code">{redirectUri}</code>

      <label class="field">
        <span>Client ID</span>
        <input type="text" bind:value={clientId} placeholder="e.g. 8f3a1c..." required />
      </label>

      <label class="field">
        <span>Client Secret {auth.hasClientSecret ? '(saved - leave blank to keep)' : ''}</span>
        <input
          type="password"
          bind:value={clientSecret}
          placeholder={auth.hasClientSecret ? '••••••••••••' : 'Paste Client Secret'}
          required={!auth.hasClientSecret}
        />
      </label>

      <label class="field">
        <span>Redirect URI</span>
        <input type="text" bind:value={redirectUri} required />
      </label>

      <button class="btn secondary" type="submit" disabled={saving}>
        {saving ? 'Saving...' : 'Save Credentials'}
      </button>
    </form>

    <div class="step-box">
      <div class="step-title">
        <span class="step-num">2</span>
        <h3>Authorize Access</h3>
      </div>
      <p class="hint">
        Click below to log in with Spotify. Because this server runs on plain HTTP over LAN,
        your browser will redirect to <code>127.0.0.1</code> after login. If that page doesn't load,
        simply copy the full URL from your browser's address bar and paste it below.
      </p>

      <button
        class="btn primary"
        type="button"
        disabled={!auth.configured || connecting}
        onclick={startOAuth}
      >
        {connecting ? 'Opening Spotify...' : 'Connect with Spotify'}
      </button>

      {#if showManualBox || auth.configured}
        <form class="manual-form" onsubmit={submitManualCallback}>
          <label class="field">
            <span>Paste Redirected Callback URL</span>
            <input
              type="text"
              bind:value={callbackUrl}
              placeholder="http://127.0.0.1:8080/api/auth/callback?code=..."
              required
            />
          </label>
          <button class="btn secondary" type="submit" disabled={submittingCallback}>
            {submittingCallback ? 'Verifying...' : 'Complete Connection'}
          </button>
        </form>
      {/if}
    </div>
  </div>

  <div class="restore-bar">
    <span>Migrating from another instance?</span>
    <button
      class="btn secondary"
      type="button"
      disabled={importing}
      onclick={() => fileInput?.click()}
    >
      {importing ? 'Importing...' : 'Import DB Backup'}
    </button>
    <input
      bind:this={fileInput}
      type="file"
      accept=".db,.sqlite,.sqlite3"
      class="hidden-file"
      onchange={handleImportBackup}
    />
  </div>
</section>

<style>
  .setup-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-lg);
    padding: 24px;
    box-shadow: var(--shadow-card);
  }

  .setup-header h2 {
    margin: 0 0 4px;
    font-size: 20px;
  }

  .subtitle {
    margin: 0 0 18px;
    color: var(--text-secondary);
  }

  .steps-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(300px, 1fr));
    gap: 18px;
  }

  .step-box {
    background: var(--bg-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-md);
    padding: 18px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .step-title {
    display: flex;
    align-items: center;
    gap: 10px;
  }

  .step-title h3 {
    margin: 0;
    font-size: 15px;
  }

  .step-num {
    width: 24px;
    height: 24px;
    border-radius: 50%;
    background: var(--accent-dim);
    color: var(--accent);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    font-weight: 700;
    font-size: 12px;
  }

  .hint {
    margin: 0;
    color: var(--text-secondary);
    font-size: 13px;
  }

  .redir-code {
    display: block;
    background: var(--bg-base);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    font-family: var(--font-mono);
    font-size: 12px;
    color: var(--accent);
    word-break: break-all;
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

  .field input {
    background: var(--bg-base);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    outline: none;
  }

  .field input:focus {
    border-color: var(--accent);
  }

  .manual-form {
    display: flex;
    flex-direction: column;
    gap: 10px;
    padding-top: 10px;
    border-top: 1px solid var(--border-subtle);
  }

  .btn {
    border: none;
    border-radius: var(--radius-pill);
    padding: 9px 16px;
    font-weight: 600;
    transition: background 0.15s ease, opacity 0.15s ease;
    align-self: flex-start;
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

  .btn.secondary:hover:not(:disabled) {
    background: var(--border-subtle);
  }

  .alert {
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    margin-bottom: 14px;
    font-size: 13px;
  }

  .alert.error {
    background: var(--danger-dim);
    color: #fca5a5;
    border: 1px solid rgba(239, 68, 68, 0.35);
  }

  .alert.success {
    background: var(--accent-dim);
    color: #86efac;
    border: 1px solid rgba(29, 185, 84, 0.35);
  }

  .restore-bar {
    margin-top: 18px;
    padding-top: 16px;
    border-top: 1px solid var(--border-subtle);
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    color: var(--text-secondary);
    font-size: 13px;
  }

  .hidden-file {
    display: none;
  }
</style>
