// Before the first paint, or a light frame flashes on a dark machine on
// every load. Only an explicit choice is stamped: with nothing stored the
// CSS media query decides. A file, not inline, so the CSP stays strict.
try {
  var t = localStorage.getItem('ozone.theme')
  if (t === 'dark' || t === 'light') document.documentElement.dataset.theme = t
} catch (e) {
  /* private windows and blocked site data both throw on access */
}
