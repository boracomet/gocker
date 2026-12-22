// Runs before the page is drawn, so a chosen theme does not flash.
(function () {
  try {
    var t = localStorage.getItem('gocker.theme');
    if (t === 'light' || t === 'dark') document.documentElement.dataset.theme = t;
  } catch (e) { /* storage is off: follow the system */ }
})();
