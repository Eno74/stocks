import { toggleTheme, useTheme } from '../lib/theme.ts';

/** Switches between the light and dark theme; the label names the one it switches to. */
export function ThemeButton() {
  const dark = useTheme() === 'dark';
  return (
    <button type="button" className="pill pill-quiet" title={dark ? '밝은 화면으로 바꿉니다' : '어두운 화면으로 바꿉니다'} onClick={toggleTheme}>
      <svg viewBox="0 0 14 14" aria-hidden="true">
        <circle cx="7" cy="7" r="5.5" fill="none" stroke="currentColor" strokeWidth="1.3" />
        <path d="M7 1.5a5.5 5.5 0 0 1 0 11z" fill="currentColor" />
      </svg>
      <span className="pill-label">{dark ? '밝게' : '어둡게'}</span>
    </button>
  );
}
