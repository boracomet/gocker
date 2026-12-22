// Runs before the page is drawn, so the chosen look does not flash. Light unless the person chose otherwise.
(function () {
  var dark = window.matchMedia('(prefers-color-scheme: dark)');
  function read() { try { return localStorage.getItem('gocker.theme') || 'light'; } catch (e) { return 'light'; } }
  function apply(choice) { document.documentElement.dataset.theme = choice === 'dark' || (choice === 'system' && dark.matches) ? 'dark' : 'light'; }
  // choice is "light", "dark" or "system".
  window.gockerTheme = {
    get: read,
    set: function (choice) { try { localStorage.setItem('gocker.theme', choice); } catch (e) { /* not kept */ } apply(choice); },
  };
  dark.addEventListener('change', function () { apply(read()); });
  apply(read());
})();
