// Screenshots the public landing page (GET /) scene by scene, for review.
//
//   node harness/landing-shots.mjs
//
// Env: APP_URL (default http://127.0.0.1:8787), OUT_DIR (default tmp/landing).
//
// Why not ui-tour.mjs: that script signs up through the dashboard, and its
// signup step still fills an email field that commit 725483c removed when
// sign-in became GitHub-only. The landing page needs no session at all.
//
// Why not fullPage: the "It explains the problem" scene is pinned, so a
// full-page capture of it is meaningless -- you get one tall smear of a
// section that is only ever meant to be seen one viewport at a time. Instead
// this drives the scroll to a set offset, lets Lenis and ScrollTrigger
// settle, and shoots the viewport.
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright";

const APP = process.env.APP_URL || "http://127.0.0.1:8787";
const OUT = process.env.OUT_DIR || "tmp/landing";
mkdirSync(OUT, { recursive: true });

// Scene id -> how far into that scene to shoot (0 = its top, 0.5 = halfway).
// The pinned scene gets several, because its whole point is what happens
// across the pin.
const SHOTS = [
  ["hero", 0.0, "01-hero"],
  ["hero", 0.55, "02-hero-dolly"],
  ["connect", 0.3, "03-connect"],
  ["watches", 0.3, "04-watches"],
  ["explains", 0.05, "05-explains-arrive"],
  ["explains", 0.42, "06-explains-facts"],
  ["explains", 0.72, "07-explains-typing"],
  ["explains", 0.88, "08-explains-done"],
  ["checks", 0.35, "09-checks"],
  ["proof", 0.3, "10-proof"],
  ["start", 0.4, "11-cta"],
];

// Long enough for the once-per-scene reveals to FINISH, not just start. The
// count-ups run 1.5s and the status-badge sequence in "It checks the fix"
// runs about 3s before Rivet appears; shooting early catches "1,270" on its
// way to "1,284", or an empty pane, and reads as a bug in the page rather
// than in the camera.
async function settle(page, ms = 3800) {
  await page.waitForTimeout(ms);
}

async function shootAll(page, tag, noJS) {
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => { if (m.type() === "error") errors.push(m.text()); });
  const failed = [];
  page.on("response", (r) => { if (r.status() >= 400 && !r.url().includes("gsap")) failed.push(`${r.status()} ${r.url()}`); });

  await page.goto(APP + "/", { waitUntil: "load" });
  await settle(page, 1600);
  await page.screenshot({ path: join(OUT, `${tag}-00-top.png`) });

  // Without JS, page.evaluate is unavailable -- and nothing pins, so the whole
  // page is one honest tall document. A full-page shot is the right capture
  // here, which it never is for the pinned scenes.
  if (noJS) {
    await page.screenshot({ path: join(OUT, `${tag}-full.png`), fullPage: true });
    return { errors, failed, overflow: { scrollW: 0, innerW: 0 } };
  }

  for (const [id, frac, name] of SHOTS) {
    // Compute the target offset inside the scene. For a pinned section the
    // pin spacer makes the element taller than the viewport, which is exactly
    // the range we want to sample across.
    const y = await page.evaluate(([id, frac]) => {
      let el = document.getElementById(id);
      if (!el) return null;
      // ScrollTrigger wraps a pinned section in a .pin-spacer, and it is the
      // spacer that carries the scroll distance -- the section itself stays
      // one viewport tall. Measuring the section instead would squeeze every
      // shot of a pinned scene into its first hundred pixels.
      if (el.parentElement && el.parentElement.classList.contains("pin-spacer")) {
        el = el.parentElement;
      }
      const top = el.getBoundingClientRect().top + window.scrollY;
      const span = Math.max(el.offsetHeight - window.innerHeight, 0);
      return top + span * frac;
    }, [id, frac]);
    if (y === null) { console.log(`skip ${name}: no #${id}`); continue; }
    await page.evaluate((y) => window.scrollTo(0, y), y);
    await settle(page);
    await page.screenshot({ path: join(OUT, `${tag}-${name}.png`) });
  }

  const overflow = await page.evaluate(() => ({
    scrollW: document.documentElement.scrollWidth,
    innerW: window.innerWidth,
  }));
  return { errors, failed, overflow };
}

const browser = await chromium.launch();
const report = {};
try {
  for (const [tag, viewport, opts, prep] of [
    ["desktop", { width: 1440, height: 900 }, {}, null],
    ["mobile", { width: 390, height: 844 }, {}, null],
    ["reduced", { width: 1440, height: 900 }, { reducedMotion: "reduce" }, null],
    // The two fallback tiers. These are the whole reason the hidden states
    // are gated on html.lp-js, so they have to be exercised, not assumed: a
    // page that goes blank when a script 404s is worse than one with no
    // motion at all.
    ["nogsap", { width: 1440, height: 900 }, {},
      (page) => page.route("**/gsap.min.js", (r) => r.abort())],
    ["nojs", { width: 1440, height: 900 }, { javaScriptEnabled: false }, null],
  ]) {
    const ctx = await browser.newContext({ viewport, ...opts });
    const page = await ctx.newPage();
    if (prep) await prep(page);
    report[tag] = await shootAll(page, tag, opts.javaScriptEnabled === false);
    await ctx.close();
  }
} finally {
  await browser.close();
}

for (const [tag, r] of Object.entries(report)) {
  const horizontalOverflow = r.overflow.scrollW > r.overflow.innerW;
  console.log(JSON.stringify({ tag, horizontalOverflow, ...r.overflow, jsErrors: r.errors.slice(0, 6), failedRequests: r.failed.slice(0, 6) }));
}
console.log(JSON.stringify({ screenshots: OUT }));
