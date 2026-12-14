// Runs as a blocking script in <head>, before first paint, so the page never
// flashes the wrong theme. Kept dependency-free and tiny; not bundled.
(function () {
  var choice = 'system';
  try {
    choice = localStorage.getItem('nook-theme') || 'system';
  } catch (e) {
    // Storage can be unavailable (private mode); fall back to the system theme.
  }
  if (choice !== 'light' && choice !== 'dark') {
    choice = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  }
  document.documentElement.dataset.theme = choice;
})();
