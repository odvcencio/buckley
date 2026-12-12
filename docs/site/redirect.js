(function () {
  function redirect() {
    var link = document.getElementById('redirect-link');
    if (!link) return;
    var href = link.getAttribute('href');
    if (!href) return;
    window.location.replace(href + window.location.search + window.location.hash);
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', redirect);
  } else {
    redirect();
  }
})();
