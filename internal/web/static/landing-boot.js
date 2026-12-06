// Runs synchronously in <head> on the landing page only.
//
// Every pre-reveal hidden state in landing.css (opacity:0, blur, un-typed
// text) is scoped to html.lp-js. Setting that class here, before first paint,
// is what makes the reveals possible without a flash of visible content --
// and what makes the page readable when the motion never arrives: if
// landing.js or gsap 404s, is blocked by the CSP, or throws, nothing is
// hidden in the first place. An inline <script> would be simpler but the CSP
// (script-src 'self') forbids it, hence this file.
//
// Reduced motion keeps the plain page too: landing.js fades sections in, but
// never hides them first.
(function () {
  try {
    if (!window.matchMedia || !window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      document.documentElement.className += " lp-js";
    }
  } catch (e) { /* no matchMedia: leave the page visible */ }
})();
