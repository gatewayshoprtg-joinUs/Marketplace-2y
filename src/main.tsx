import { createRoot } from 'react-dom/client';
import { registerSW } from 'virtual:pwa-register';
import App from './App.tsx';
import { installBackendAdapter } from './lib/backendAdapter';
import './index.css';

installBackendAdapter();
registerSW({ immediate: true });

createRoot(document.getElementById('root')!).render(<App />);
