// The fold arrow of every expand/collapse button: points down while folded and turns over (CSS,
// styles/layout.css) while the button's aria-expanded is true. Sized to the text beside it.
export function Chevron() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true" className="chevron">
      <path d="M4 6l4 4 4-4" />
    </svg>
  );
}
