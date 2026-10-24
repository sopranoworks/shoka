import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { librarianStatus, refreshLibrarianStatus, reloadLibrarianConfig } from '../lib/librarianStatus'
import styles from './LibrarianStatusPage.module.css'

// Human labels for the server's health kinds, for the classifier and the ranking judge. Never
// shows the API key.
const KIND_LABEL: Record<string, string> = {
  ready: 'Ready',
  model_not_found: 'Model not found',
  auth_failed: 'Authentication failed (check the environment API key)',
  unreachable: 'Endpoint unreachable',
  misconfigured: 'Misconfigured',
  unconfigured: 'Not configured',
  unknown: 'Not checked yet',
}

// LibrarianStatusPage shows whether ask_the_librarian is on and the health of the two roles it
// searches with (the embedding classifier and the ranking judge), and a manual Refresh that
// re-probes them on demand. The page reads the CACHED snapshot on load - only Refresh makes a real
// call.
export function LibrarianStatusPage() {
  const qc = useQueryClient()
  const [refreshing, setRefreshing] = useState(false)
  const [reloading, setReloading] = useState(false)
  const q = useQuery({ queryKey: ['librarian-status'], queryFn: librarianStatus })

  async function onRefresh() {
    setRefreshing(true)
    try {
      const fresh = await refreshLibrarianStatus()
      qc.setQueryData(['librarian-status'], fresh)
    } finally {
      setRefreshing(false)
    }
  }

  async function onReload() {
    setReloading(true)
    try {
      const fresh = await reloadLibrarianConfig()
      qc.setQueryData(['librarian-status'], fresh)
    } finally {
      setReloading(false)
    }
  }

  const s = q.data
  const on = !!s?.configured

  return (
    <div className={styles.page}>
      <h1 className={styles.title}>Librarian</h1>
      <p className={styles.intro}>
        ask_the_librarian is semantic search: it returns the passages the search ranks for a question,
        and no model writes an answer over them. It needs no chat model of its own; what it searches
        with is the classifier&apos;s embedding model and the ranking judge below. API keys are read
        from the server environment and are never shown here.
      </p>

      {q.isLoading ? (
        <p>Loading…</p>
      ) : (
        <div className={styles.card}>
          <div className={styles.row}>
            <span className={styles.label}>ask_the_librarian</span>
            <span className={on ? styles.ok : styles.bad} data-testid="librarian-kind">
              {on ? 'On' : 'Off'}
            </span>
          </div>
          {s?.detail && (
            <div className={styles.row}>
              <span className={styles.label}>Detail</span>
              <span data-testid="librarian-detail">{s.detail}</span>
            </div>
          )}
        </div>
      )}

      {s?.classifier && (
        <>
          <h2 className={styles.title} style={{ marginTop: '1.5rem' }}>Classifier</h2>
          <div className={styles.card} data-testid="classifier-section">
            <div className={styles.row}>
              <span className={styles.label}>Status</span>
              <span className={s.classifier.enabled ? styles.ok : styles.bad} data-testid="classifier-status">
                {s.classifier.enabled
                  ? (s.classifier.error ? 'Error ✗' : 'Active ✓')
                  : 'Not configured'}
              </span>
            </div>
            {s.classifier.enabled && s.classifier.provider && (
              <div className={styles.row}>
                <span className={styles.label}>Provider</span>
                <span>{s.classifier.provider}</span>
              </div>
            )}
            {s.classifier.enabled && s.classifier.model && (
              <div className={styles.row}>
                <span className={styles.label}>Embedding Model</span>
                <span data-testid="classifier-model">{s.classifier.model}</span>
              </div>
            )}
            {s.classifier.enabled && s.classifier.baseUrl && (
              <div className={styles.row}>
                <span className={styles.label}>Base URL</span>
                <span>{s.classifier.baseUrl}</span>
              </div>
            )}
            {s.classifier.enabled && !s.classifier.error && (
              <div className={styles.row}>
                <span className={styles.label}>Vector Indices</span>
                <span>{s.classifier.projectCount} project{s.classifier.projectCount !== 1 ? 's' : ''} indexed</span>
              </div>
            )}
            {s.classifier.error && (
              <div className={styles.row}>
                <span className={styles.label}>Error</span>
                <span className={styles.bad}>{s.classifier.error}</span>
              </div>
            )}
            {s.classifier.enabled && s.classifier.checkedAt && (
              <div className={styles.row}>
                <span className={styles.label}>Last checked</span>
                <span>{s.classifier.checkedAt}</span>
              </div>
            )}
          </div>
          <p className={styles.intro} data-testid="classifier-config-note">
            The classifier's embedding endpoint is set in the server config file
            (<code>librarian.classifier.embedding_base_url</code>) and applied by
            &ldquo;Reload from config file&rdquo; below — it is not editable here.
          </p>
        </>
      )}

      {s?.ranking && (
        <>
          <h2 className={styles.title} style={{ marginTop: '1.5rem' }}>Ranking</h2>
          <div className={styles.card} data-testid="ranking-section">
            <div className={styles.row}>
              <span className={styles.label}>Status</span>
              <span
                className={s.ranking.kind === 'ready' ? styles.ok : styles.bad}
                data-testid="ranking-status"
              >
                {s.ranking.configured ? (KIND_LABEL[s.ranking.kind ?? 'unknown'] ?? s.ranking.kind) : 'Not configured'}
              </span>
            </div>
            {s.ranking.configured && s.ranking.provider && (
              <div className={styles.row}>
                <span className={styles.label}>Provider</span>
                <span>{s.ranking.provider}</span>
              </div>
            )}
            {s.ranking.configured && s.ranking.model && (
              <div className={styles.row}>
                <span className={styles.label}>Model</span>
                <span data-testid="ranking-model">{s.ranking.model}</span>
              </div>
            )}
            {s.ranking.configured && s.ranking.kind && s.ranking.kind !== 'ready' && s.ranking.detail && (
              <div className={styles.row}>
                <span className={styles.label}>Detail</span>
                <span className={styles.bad}>{s.ranking.detail}</span>
              </div>
            )}
            {s.ranking.configured && s.ranking.checkedAt && (
              <div className={styles.row}>
                <span className={styles.label}>Last checked</span>
                <span>{s.ranking.checkedAt}</span>
              </div>
            )}
          </div>
          <p className={styles.intro} data-testid="ranking-config-note">
            The ranking judge is set in the server config file (<code>librarian.rerank_provider</code>,
            <code>librarian.rerank_url</code>) and applied by &ldquo;Reload from config file&rdquo; below —
            it is not editable here.
          </p>
        </>
      )}

      <div className={styles.actions}>
        <button
          className={styles.refresh}
          onClick={onRefresh}
          disabled={refreshing || reloading}
          data-testid="librarian-refresh"
        >
          {refreshing ? 'Checking…' : 'Refresh status'}
        </button>
        <button
          className={styles.refresh}
          onClick={onReload}
          disabled={refreshing || reloading}
          data-testid="librarian-reload"
        >
          {reloading ? 'Reloading…' : 'Reload from config file'}
        </button>
      </div>
      <p className={styles.intro}>
        To change the classifier&apos;s embedding endpoint or the ranking judge without restarting Shoka,
        edit the server&apos;s config file (the <code>librarian</code> block), then Reload. Shoka re-reads
        the file and probes each role once; the change takes effect immediately and persists because it
        lives in the file you edited (Shoka never writes the config). A role that does not answer is
        still installed, and the reason is shown above. Whether ask_the_librarian is on is decided when
        the server starts.
      </p>
    </div>
  )
}
