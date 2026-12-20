import React from 'react';
import ReactDOM from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import { ApiProvider, restoreSession } from '@flowcbt/api-client';
import { ThemeProvider, ToastProvider } from '@flowcbt/ui';
// theme.css diimpor sekali oleh @flowcbt/ui (index.tsx).
import '@flowcbt/ui/src/styles.css';
import App from './app';

if ('serviceWorker' in navigator) {
  // BASE_URL = '/exam/' di produksi (vite base) agar SW terdaftar pada scope yang benar.
  window.addEventListener('load', () =>
    navigator.serviceWorker.register(import.meta.env.BASE_URL + 'sw.js').catch(() => {}),
  );
}

// Pulihkan sesi (rotasi refresh token) sebelum render pertama agar route guard
// tidak memantul ke /login saat reload; offline gagal cepat dan tetap render.
restoreSession().finally(() => {
  ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
      <ThemeProvider>
        <ToastProvider>
          <ApiProvider>
            <BrowserRouter>
              <App />
            </BrowserRouter>
          </ApiProvider>
        </ToastProvider>
      </ThemeProvider>
    </React.StrictMode>,
  );
});
