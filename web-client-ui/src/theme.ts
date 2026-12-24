// Keep the document theme in sync with the live OS color-scheme preference.
export function watchColorScheme(root: HTMLElement, query: MediaQueryList): void {
  const apply = (matches: boolean) => {
    root.classList.toggle('dark', matches)
  }
  apply(query.matches)
  query.addEventListener('change', (event) => apply(event.matches))
}
