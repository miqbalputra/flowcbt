import { useCallback, useEffect, useState } from 'react'
import { useLocation } from 'react-router-dom'
import { preparePWAUpdateReopen, subscribePWAUpdates } from '@/lib/pwaRegister'
import { PWAUpdateDeferredError, shouldDeferPWAUpdate } from '@/lib/pwaUpdateUtils'
import { COPY } from '@/lib/messageCatalog'
import { toast } from './toast'

type Phase = 'checking' | 'ready' | 'deferred' | 'confirming' | 'reopen'

/** Prompt lifecycle natural: tidak ada aktivasi/claim/reload paksa. Worker baru
 * menunggu sampai seluruh client lama ditutup oleh pengguna. */
export function PWAUpdatePrompt() {
  const location = useLocation()
  const [available, setAvailable] = useState(false)
  const [phase, setPhase] = useState<Phase>('checking')
  const [instruction, setInstruction] = useState('')

  useEffect(() => subscribePWAUpdates(() => setAvailable(true)), [])

  const checkAttempts = useCallback(async () => {
    setPhase('checking')
    const defer = await shouldDeferPWAUpdate(location.pathname)
    setPhase(defer ? 'deferred' : 'ready')
  }, [location.pathname])

  useEffect(() => {
    if (available) void checkAttempts()
  }, [available, checkAttempts])

  async function prepareReopen() {
    if (phase !== 'ready') return
    setPhase('confirming')
    try {
      const message = await preparePWAUpdateReopen(async () => {
        // Ini hanya recheck untuk instruksi pengguna, bukan consent kepada worker.
        if (await shouldDeferPWAUpdate(location.pathname)) throw new PWAUpdateDeferredError()
      })
      setInstruction(message)
      setPhase('reopen')
    } catch (error) {
      if (error instanceof PWAUpdateDeferredError) {
        setPhase('deferred')
        return
      }
      setPhase('ready')
      toast(COPY.pwa.failed, 'error')
    }
  }

  if (!available) return null
  return (
    <section
      className="fixed inset-x-4 bottom-20 z-[60] mx-auto max-w-md rounded-lg border border-primary-line bg-surface p-4 shadow-lg"
      aria-live="polite"
      aria-labelledby="pwa-update-title"
    >
      <h2 id="pwa-update-title" className="text-sm font-semibold text-text">{COPY.pwa.title}</h2>
      <p className="mt-1 text-sm text-muted">
        {phase === 'checking' && COPY.pwa.checking}
        {phase === 'ready' && COPY.pwa.ready}
        {phase === 'deferred' && COPY.pwa.deferred}
        {phase === 'confirming' && COPY.pwa.confirming}
        {phase === 'reopen' && instruction}
      </p>
      <div className="mt-3 flex flex-wrap justify-end gap-2">
        {phase !== 'confirming' && (
          <button type="button" className="btn-quiet min-h-11" onClick={() => setAvailable(false)}>
            {COPY.pwa.later}
          </button>
        )}
        {phase === 'ready' && (
          <button type="button" className="btn-primary min-h-11" onClick={() => void prepareReopen()}>
            {COPY.pwa.confirm}
          </button>
        )}
      </div>
    </section>
  )
}
