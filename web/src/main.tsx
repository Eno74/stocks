import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import App from './App.tsx';
import { startApp } from './bootstrap.ts';
import { watchTheme } from './lib/theme.ts';
import './styles/tokens.css';
import './style.css';
import './styles/layout.css';
import './stocks/stocks.css';

watchTheme();
startApp();

const root = document.getElementById('root');
if (root === null) throw new Error('#root is missing from index.html');
createRoot(root).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
