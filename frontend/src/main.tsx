import { StrictMode, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { BrowserRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider, useQueryClient } from '@tanstack/react-query'
import './fonts.css'
import App from './App'
import { ErrorBoundary } from './components/ErrorBoundary'
import { ToastProvider } from './components/toast'
import { PWAUpdatePrompt } from './components/PWAUpdatePrompt'
import { registerSessionCleanup } from './lib/api'
import { clearStaffQueryCache } from './lib/staffSession'
import { clearStudentImportDrafts } from './lib/studentImportCleanup'
import { useAuth } from './stores/auth'
import { initWebVitals } from './lib/telemetry'
import './styles.css'

initWebVitals()

function SessionCleanupBridge() {
  const queryClient = useQueryClient()
  useEffect(() => {
    const unregister = registerSessionCleanup(async scope => {
      if (scope === 'staff') {
        clearStudentImportDrafts()
        await clearStaffQueryCache(queryClient)
        const auth = useAuth.getState()
        if (auth.session?.kind === 'staff') auth.logout()
        if (useAuth.getState().session?.kind === 'staff') {
          throw new Error('Profil staf masih tersisa setelah cleanup.')
        }
      }
    })
    return () => { unregister() }
  }, [queryClient])
  return null
}

const qc = new QueryClient({
  defaultOptions: {
    queries: {
      // Ulang hanya bila gagal jaringan/server (status 0/5xx) — 4xx bukan
      // kesalahan yang bisa pulang dengan dicoba lagi.
      retry: (failureCount, error) => {
        const status = (error as { status?: number } | null)?.status ?? 0
        return status !== 400 && status !== 401 && status !== 403 && status !== 404 && failureCount < 1
      },
      refetchOnWindowFocus: false,
      staleTime: 10_000,
    },
  },
})

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <SessionCleanupBridge />
      <BrowserRouter>
        <ErrorBoundary>
          <ToastProvider>
            <App />
            <PWAUpdatePrompt />
          </ToastProvider>
        </ErrorBoundary>
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>,
)
