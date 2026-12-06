// Fix Assistant -- motion for the landing page at GET /. Loaded only there.
//
// Vendored libraries (CSP is script-src 'self', so no CDN at runtime; these
// were downloaded once at dev time and committed. There is no package.json to
// record versions in, so they are recorded here):
//   gsap 3.13.0            -> gsap.min.js
//   gsap ScrollTrigger 3.13.0 -> scrolltrigger.min.js
//   lenis 1.3.30           -> lenis.min.js
//
// Three tiers, in order of preference:
//   1. full motion   -- GSAP + ScrollTrigger + Lenis, scrubbed camera moves
//   2. no libraries  -- IntersectionObserver reveals (a 404 or a blocked file)
//   3. reduced motion -- nothing hidden, nothing animated; see landing-boot.js
//
// Tier 3 needs no code here at all: landing-boot.js withholds html.lp-js, so
// landing.css hides nothing, and this file returns early. That is also why
// every hidden state lives in CSS under html.lp-js rather than being set from
// JS -- content must never depend on a script finishing to become visible.
//
// Only transform, opacity and filter are animated.
(function () {
  "use strict";

  var EASE = "expo.out"; // visually ~cubic-bezier(.16,1,.3,1) without CustomEase
  var root = document.documentElement;
  var reduced = !root.classList.contains("lp-js");

  // ---- Tier 3: reduced motion (or no matchMedia). Nothing to do. --------
  if (reduced) return;

  var hasGsap = !!(window.gsap && window.ScrollTrigger);

  // ---- Text splitting --------------------------------------------------
  // Manual, rather than vendoring SplitText: fewer bytes, no licence
  // question, and full control of the accessibility markup. The phrase goes
  // on the parent as aria-label and the pieces are aria-hidden, so a screen
  // reader gets one clean string instead of a stream of letters.
  function split(el, mode) {
    var text = el.textContent;
    var hadHTML = el.children.length > 0;
    // Only split plain text. A headline containing markup (a <span class=
    // "gold">, a <code>) is left whole and revealed as one block.
    if (hadHTML) return null;
    el.setAttribute("aria-label", text);
    el.textContent = "";
    var units = mode === "char" ? text.split("") : text.split(/(\s+)/);
    var made = [];
    units.forEach(function (u) {
      if (u === "") return;
      if (/^\s+$/.test(u)) { el.appendChild(document.createTextNode(u)); return; }
      var s = document.createElement("span");
      s.className = mode === "char" ? "lp-c" : "lp-w";
      s.setAttribute("aria-hidden", "true");
      s.textContent = u;
      el.appendChild(s);
      made.push(s);
    });
    return made;
  }

  var splits = [];
  Array.prototype.forEach.call(document.querySelectorAll("[data-split]"), function (el) {
    var made = split(el, el.getAttribute("data-split"));
    if (made) splits.push({ el: el, parts: made });
    else el.setAttribute("data-reveal", ""); // fall back to a block reveal
  });

  // ---- Tier 2: no GSAP. IntersectionObserver reveals. -------------------
  if (!hasGsap) {
    var show = function (el) { el.style.transition = "opacity .7s cubic-bezier(.16,1,.3,1), transform .7s cubic-bezier(.16,1,.3,1)"; el.style.opacity = "1"; el.style.transform = "none"; };
    // Includes the hero intro elements: html.lp-js hides them, so leaving
    // them out would make the fallback worse than no JS at all.
    var targets = document.querySelectorAll("[data-reveal], [data-beat], .lp-w, .lp-c, [data-cheer], .lp-spark rect, .lp-top, .lp-hero .lp-glow, .lp-hero [data-dolly]");
    if (!window.IntersectionObserver) {
      Array.prototype.forEach.call(targets, show);
      return;
    }
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (e) { if (e.isIntersecting) { show(e.target); io.unobserve(e.target); } });
    }, { rootMargin: "0px 0px -12% 0px" });
    Array.prototype.forEach.call(targets, function (el) { io.observe(el); });
    // Typed text and the badge flip just land in their final state.
    Array.prototype.forEach.call(document.querySelectorAll("[data-type]"), function (el) {
      if ("value" in el) el.value = el.getAttribute("data-type"); else el.textContent = el.getAttribute("data-type");
    });
    // html.lp-js is set, so the badges are stacked in one spot; show only the
    // last ("Fixed"), or all three print on top of each other.
    Array.prototype.forEach.call(document.querySelectorAll("[data-flipper]"), function (f) {
      var bs = f.querySelectorAll(".badge");
      Array.prototype.forEach.call(bs, function (el, i) { el.style.opacity = i === bs.length - 1 ? "1" : "0"; });
    });
    return;
  }

  // ---- Tier 1: full motion ---------------------------------------------
  var gsap = window.gsap;
  var ScrollTrigger = window.ScrollTrigger;
  gsap.registerPlugin(ScrollTrigger);
  // Stop a collapsing mobile URL bar from re-triggering every pin.
  ScrollTrigger.config({ ignoreMobileResize: true });

  // Lenis, wired to GSAP's ticker. Without routing Lenis through
  // ScrollTrigger.update and gsap.ticker, pinned sections stutter.
  var lenis = null;
  if (window.Lenis) {
    lenis = new window.Lenis({
      duration: 1.1,
      smoothWheel: true,
      // Never hijack touch momentum: that is the single most common way these
      // pages feel broken on iOS.
      smoothTouch: false,
      // Leave in-page anchors and the skip link to the browser.
      anchors: false
    });
    lenis.on("scroll", ScrollTrigger.update);
    gsap.ticker.add(function (time) { lenis.raf(time * 1000); });
    gsap.ticker.lagSmoothing(0);
    // In-page links must still work. The skip link is excluded: it has to
    // move keyboard focus, not just the viewport, and preventDefault alone
    // would scroll the page while leaving focus stranded in the header.
    Array.prototype.forEach.call(document.querySelectorAll('a[href^="#"]:not(.skip)'), function (a) {
      a.addEventListener("click", function (ev) {
        var t = document.querySelector(a.getAttribute("href"));
        if (!t) return;
        ev.preventDefault();
        lenis.scrollTo(t, {
          offset: -10,
          onComplete: function () {
            // Send focus along with the viewport, so a keyboard user lands
            // where a mouse user is looking.
            t.setAttribute("tabindex", "-1");
            t.focus({ preventScroll: true });
          }
        });
      });
    });
  }

  var mm = gsap.matchMedia();
  var MOBILE = "(max-width: 760px)";
  var DESKTOP = "(min-width: 761px)";

  // The header fades in once the hero is behind you.
  gsap.to(".lp-top", {
    opacity: 1, duration: .8, ease: EASE,
    scrollTrigger: { trigger: ".lp-hero", start: "bottom 80%", toggleActions: "play none none reverse" }
  });

  // --- Reveals: play once at their own speed. Never scrubbed -- scrubbing
  // a stagger is what makes scroll pages feel rubbery.
  function revealScene(scene) {
    var tl = gsap.timeline({
      scrollTrigger: { trigger: scene, start: "top 72%", once: true }
    });
    var heads = scene.querySelectorAll("[data-split]");
    Array.prototype.forEach.call(heads, function (h) {
      var parts = h.querySelectorAll(".lp-w, .lp-c");
      if (!parts.length) return;
      var isChar = h.getAttribute("data-split") === "char";
      tl.to(parts, {
        opacity: 1, y: 0, filter: "blur(0px)",
        duration: isChar ? .9 : 1.1,
        stagger: isChar ? .018 : .038,
        ease: EASE,
        // A lingering filter keeps a big element on its own compositor layer
        // for the rest of the session.
        onComplete: function () { gsap.set(parts, { filter: "none", willChange: "auto" }); }
      }, heads[0] === h ? 0 : "-=0.75");
    });
    var rest = scene.querySelectorAll("[data-reveal]");
    if (rest.length) tl.to(rest, { opacity: 1, y: 0, duration: .9, stagger: .07, ease: EASE }, heads.length ? "-=0.65" : 0);
    return tl;
  }

  // Pre-reveal offsets are set from JS (not CSS) because they are purely
  // motion state: the CSS only ever hides with opacity, so tier 2 and tier 3
  // never inherit a translate they cannot undo.
  Array.prototype.forEach.call(document.querySelectorAll(".lp-w, .lp-c"), function (el) {
    gsap.set(el, { y: 26, filter: "blur(12px)" });
  });
  gsap.set("[data-reveal]", { y: 18 });
  gsap.set("[data-beat]", { y: 26 });

  Array.prototype.forEach.call(document.querySelectorAll(".lp-scene"), revealScene);

  // The hero opens on load, not on scroll: black screen, the glow fades up,
  // the headline reveals (revealScene above fires immediately, since the
  // hero's top is already past its start), then the product pane slides in
  // tilted. Without this the pane just sits there until you scroll.
  (function heroIntro() {
    var glow = document.querySelector(".lp-hero .lp-glow");
    var shot = document.querySelector(".lp-hero [data-dolly]");
    var tl = gsap.timeline();
    if (glow) tl.to(glow, { opacity: 1, duration: 1.5, ease: "power2.out" }, 0);
    if (shot) tl.fromTo(shot, { opacity: 0, y: 80 }, { opacity: 1, y: 0, duration: 1.5, ease: EASE }, .85);
  })();

  // --- Camera: scrubbed. Tilt halves on mobile. -------------------------
  function camera(ctx) {
    var mob = ctx.conditions.mobile;
    var tiltY = mob ? 8 : 15;
    var tiltX = mob ? 4 : 8;

    // Hero: a dolly in, straightening as it comes.
    var hero = document.querySelector(".lp-hero [data-dolly]");
    if (hero) {
      gsap.fromTo(hero.querySelector(".lp-pane"),
        { rotateY: -tiltY, rotateX: tiltX, scale: .9, y: mob ? 20 : 44 },
        {
          rotateY: 0, rotateX: 0, scale: mob ? 1 : 1.05, y: mob ? 0 : -10, ease: "none",
          scrollTrigger: { trigger: ".lp-hero", start: "top top", end: "bottom top", scrub: true }
        });
      gsap.to(".lp-hero .lp-stage", {
        y: -70, opacity: 0, ease: "none",
        scrollTrigger: { trigger: ".lp-hero", start: "top top", end: "60% top", scrub: true }
      });
    }

    // Feature scenes: each one pins and the pane straightens as you scroll
    // through it, so the camera move happens while the scene holds the
    // viewport. Ranges are deliberately short -- the live scene below is the
    // only one that earns a long hold, and four long pins in a row turn a
    // page into a hostage situation.
    //
    // refreshPriority makes them recalculate top-of-page first. Pinning adds
    // height, so a lower scene measured before a higher one has been pinned
    // measures against a page length that is about to change.
    var PRIORITY = { connect: 5, watches: 4, checks: 2 }; // explains is 3
    Array.prototype.forEach.call(document.querySelectorAll("[data-tilt]"), function (el, i) {
      var scene = el.closest(".lp-scene");
      var dir = i % 2 === 0 ? 1 : -1;
      gsap.fromTo(el.querySelector(".lp-pane"),
        { rotateY: tiltY * dir, rotateX: tiltX, scale: .92, y: 50 },
        {
          rotateY: 0, rotateX: 0, scale: 1.02, y: 0, ease: "none",
          scrollTrigger: {
            trigger: scene,
            start: "top top",
            end: mob ? "+=45%" : "+=80%",
            pin: true,
            anticipatePin: 1,
            scrub: .8,
            refreshPriority: PRIORITY[scene.id] || 0
          }
        });
    });

    // Floating shapes drift at their own rates. Depth-of-field: the further
    // back, the blurrier and the slower.
    Array.prototype.forEach.call(document.querySelectorAll(".lp-shapes i"), function (el, i) {
      gsap.to(el, {
        yPercent: (i % 2 ? 26 : -30) - i * 4, ease: "none",
        scrollTrigger: { trigger: el.closest(".lp-scene"), start: "top bottom", end: "bottom top", scrub: true }
      });
    });

    // The glow breathes with the scroll rather than sitting still -- except
    // the hero's, which heroIntro fades up on load and must not be re-hidden.
    Array.prototype.forEach.call(document.querySelectorAll(".lp-scene:not(.lp-hero) .lp-glow"), function (el) {
      gsap.fromTo(el, { scale: .86, opacity: .55 }, {
        scale: 1.08, opacity: 1, ease: "none",
        scrollTrigger: { trigger: el.closest(".lp-scene"), start: "top bottom", end: "center center", scrub: true }
      });
    });
  }

  mm.add({ mobile: MOBILE, desktop: DESKTOP }, camera);

  // --- Live UI moments --------------------------------------------------

  // 1. "Connect your app": the address types itself, then the builder tiles
  //    tick across and the button lands.
  (function connectScene() {
    var input = document.querySelector('[data-type]');
    if (!input) return;
    var full = input.getAttribute("data-type");
    var st = { i: 0 };
    var scene = input.closest(".lp-scene");
    var tl = gsap.timeline({ scrollTrigger: { trigger: scene, start: "top 55%", once: true } });
    tl.to(st, {
      i: full.length, snap: "i", duration: 1.15, ease: "none",
      onUpdate: function () {
        var s = full.slice(0, Math.round(st.i));
        if ("value" in input) input.value = s; else input.textContent = s;
      }
    });
    // The builder tiles tick across, then settle back on Lovable -- the
    // address that just typed itself is a .lovable.app one, and the next
    // scene says "Fix it with Lovable". Ending on v0 would quietly
    // contradict both.
    var picks = scene.querySelectorAll("[data-pick]");
    tl.to({}, { duration: .25 });
    Array.prototype.forEach.call(picks, function (p) {
      tl.add(function () { if ("checked" in p) p.checked = true; }, "+=0");
      if (p.parentElement) tl.fromTo(p.parentElement, { scale: 1 }, { scale: 1.06, duration: .16, yoyo: true, repeat: 1, ease: "power2.inOut" }, "+=0.07");
    });
    if (picks.length) {
      tl.add(function () { if ("checked" in picks[0]) picks[0].checked = true; }, "+=0.2");
      if (picks[0].parentElement) tl.fromTo(picks[0].parentElement, { scale: 1 }, { scale: 1.08, duration: .22, yoyo: true, repeat: 1, ease: "power2.inOut" });
    }
    var btn = scene.querySelector("[data-pulse]");
    if (btn) tl.fromTo(btn, { scale: 1 }, { scale: 1.05, duration: .4, yoyo: true, repeat: 1, ease: "power2.inOut" }, "+=0.15");
  })();

  // 2. "Fix Assistant watches": the numbers count up, the day-bars build
  //    left to right, then the vitals badges flip in.
  (function watchScene() {
    var scene = document.getElementById("watches");
    if (!scene) return;
    var tl = gsap.timeline({ scrollTrigger: { trigger: scene, start: "top 60%", once: true } });

    Array.prototype.forEach.call(scene.querySelectorAll("[data-count]"), function (el) {
      var to = parseFloat(el.getAttribute("data-count"));
      var dec = parseInt(el.getAttribute("data-decimals") || "0", 10);
      var suffix = el.getAttribute("data-suffix") || "";
      var st = { v: 0 };
      tl.to(st, {
        v: to, duration: 1.5, ease: "power2.out",
        onUpdate: function () {
          el.textContent = (dec ? st.v.toFixed(dec) : Math.round(st.v).toLocaleString()) + suffix;
        }
      }, 0);
    });

    // GSAP owns the transform origin on SVG elements, so set it here rather
    // than in CSS; left to its default it uses 0,0 and bakes in a translate
    // that lifts the bars straight out of the viewBox.
    var bars = scene.querySelectorAll(".lp-spark rect");
    if (bars.length) {
      gsap.set(bars, { transformOrigin: "50% 100%", scaleY: 0 });
      tl.to(bars, { scaleY: 1, duration: .5, stagger: .022, ease: "power2.out" }, .25);
    }

    var flips = scene.querySelectorAll("[data-flip]");
    if (flips.length) tl.fromTo(flips, { opacity: 0, scale: .7 }, { opacity: 1, scale: 1, duration: .5, stagger: .1, ease: "back.out(1.6)" }, "-=0.35");
  })();

  // 3. "It explains the problem": the one pinned scene. An error arrives, the
  //    facts reveal in sequence, the fix message types itself, then the
  //    how-to-check line lands.
  function liveScene(ctx) {
    var scene = document.querySelector(".lp-live");
    if (!scene) return;
    var pane = scene.querySelector("[data-live-shot] .lp-pane");
    var pre = scene.querySelector("[data-typewriter]");
    var mob = ctx.conditions.mobile;

    var tl = gsap.timeline({
      scrollTrigger: {
        trigger: scene,
        start: "top top",
        // Four full-height beats of scrubbing on a phone is ten thumb-swipes.
        end: mob ? "+=150%" : "+=260%",
        pin: true,
        anticipatePin: 1,
        scrub: .8,
        refreshPriority: 3 // between #watches (4) and #checks (2)
      }
    });

    if (pane) tl.fromTo(pane, { rotateY: mob ? 6 : 11, rotateX: mob ? 3 : 6, scale: .93 }, { rotateY: 0, rotateX: 0, scale: 1, ease: "none", duration: 3 }, 0);

    // The heading has said its piece by the time the facts land; clear it out
    // so the pane gets the whole viewport.
    var stage = scene.querySelector(".lp-stage");
    if (stage) tl.to(stage, { y: -70, opacity: 0, ease: "none", duration: 1 }, 1.1);

    // Then pan the pane upward into the space the heading just vacated, like
    // a camera tilting down the page, so the fix prompt and the "how to
    // check" line arrive as the payoff instead of sitting below the fold for
    // the whole pin.
    //
    // The pane is usually SHORTER than the viewport -- what pushes its last
    // line off screen is the heading stacked above it, not its own height.
    // So the distance is measured from where the pane actually sits, not from
    // how tall it is. offsetHeight rather than getBoundingClientRect().height
    // because the latter includes the dolly's scale, which is mid-tween here.
    var shot = scene.querySelector("[data-live-shot]");
    if (shot && pane) {
      tl.to(shot, {
        ease: "none", duration: 2.6,
        y: function () {
          // The scene is pinned, so its own top is the frame of reference.
          var top = pane.getBoundingClientRect().top - scene.getBoundingClientRect().top;
          var want = Math.max(24, (window.innerHeight - pane.offsetHeight) / 2);
          return Math.min(0, -(top - want)); // never push it further down
        }
      }, 1.9);
    }

    var beats = {};
    Array.prototype.forEach.call(scene.querySelectorAll("[data-beat]"), function (el) {
      var k = el.getAttribute("data-beat");
      (beats[k] = beats[k] || []).push(el);
    });
    if (beats["1"]) tl.to(beats["1"], { opacity: 1, y: 0, duration: .5, ease: EASE }, 0);
    if (beats["2"]) tl.to(beats["2"], { opacity: 1, y: 0, duration: .5, stagger: .22, ease: EASE }, .5);
    if (beats["3"]) tl.to(beats["3"], { opacity: 1, y: 0, duration: .5, ease: EASE }, 1.5);

    // Typewriter driven by an integer with snap, then sliced. Fully
    // reversible, so scrubbing backwards un-types cleanly -- which both
    // TextPlugin and a setInterval typer do badly.
    if (pre) {
      var full = pre.textContent;
      pre.setAttribute("data-text", full);
      pre.textContent = "";
      var st = { i: 0 };
      tl.to(st, {
        i: full.length, snap: "i", duration: 2, ease: "none",
        onUpdate: function () { pre.textContent = full.slice(0, Math.round(st.i)); }
      }, 2);
    }

    var btn = scene.querySelector("[data-pulse]");
    if (btn) tl.fromTo(btn, { scale: 1 }, { scale: 1.06, duration: .3, yoyo: true, repeat: 1, ease: "power2.inOut" }, 4.1);
    if (beats["4"]) tl.to(beats["4"], { opacity: 1, y: 0, duration: .5, ease: EASE }, 4.2);

    // A lens sweep on the scene's own streak, if it has one.
    var streak = scene.querySelector(".lp-streak");
    if (streak) tl.fromTo(streak, { xPercent: 0, opacity: 0 }, { xPercent: 420, opacity: 1, duration: 1.2, ease: "none" }, 3.4);
  }
  mm.add({ mobile: MOBILE, desktop: DESKTOP }, liveScene);

  // 4. "It checks the fix": New -> Checking fix -> Fixed, then Rivet cheers
  //    and a gold streak sweeps.
  (function checkScene() {
    var scene = document.getElementById("checks");
    if (!scene) return;
    var badges = scene.querySelectorAll("[data-flipper] .badge");
    var tl = gsap.timeline({ scrollTrigger: { trigger: scene, start: "top 58%", once: true } });
    Array.prototype.forEach.call(badges, function (b, i) {
      if (i === 0) { tl.set(b, { opacity: 1 }); return; }
      tl.to(badges[i - 1], { opacity: 0, rotateX: -80, duration: .3, ease: "power2.in" }, "+=0.38")
        .fromTo(b, { opacity: 0, rotateX: 80 }, { opacity: 1, rotateX: 0, duration: .42, ease: EASE }, "-=0.1");
    });
    var cheer = scene.querySelector("[data-cheer]");
    if (cheer) tl.to(cheer, { opacity: 1, y: 0, duration: .7, ease: EASE }, "+=0.15");
    var streak = scene.querySelector(".lp-streak");
    if (streak) tl.fromTo(streak, { xPercent: 0, opacity: 0 }, { xPercent: 420, opacity: 1, duration: 1.3, ease: "none" }, "-=0.5");
  })();

  // 5. Proof: the capability figures count up.
  (function proofScene() {
    var scene = document.getElementById("proof");
    if (!scene) return;
    var tl = gsap.timeline({ scrollTrigger: { trigger: ".lp-metrics", start: "top 78%", once: true } });
    Array.prototype.forEach.call(scene.querySelectorAll("[data-count]"), function (el, i) {
      var to = parseFloat(el.getAttribute("data-count"));
      var st = { v: 0 };
      tl.to(st, {
        v: to, duration: 1.4, ease: "power2.out",
        onUpdate: function () { el.textContent = Math.round(st.v).toLocaleString(); }
      }, i * .1);
    });
  })();

  // Closing CTA: one slow sweep.
  (function closeScene() {
    var streak = document.querySelector(".lp-close .lp-streak");
    if (!streak) return;
    gsap.fromTo(streak, { xPercent: 0, opacity: 0 }, {
      xPercent: 420, opacity: 1, duration: 2.2, ease: "none",
      scrollTrigger: { trigger: ".lp-close", start: "top 65%", once: true }
    });
  })();

  // Inter swapping in reflows the page, which invalidates every start/end
  // ScrollTrigger measured before the swap. Not a nicety.
  if (document.fonts && document.fonts.ready) {
    document.fonts.ready.then(function () { ScrollTrigger.refresh(); });
  }
  window.addEventListener("load", function () { ScrollTrigger.refresh(); });
})();
