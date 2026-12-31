// Opens the web UI's pages the way a visitor sees them, light and dark, at
// desktop and phone width, and reports what no unit test does: console errors,
// failed requests, a page that never settles, a page wider than its screen.
// Leaves one screenshot per page and variant for a person (or Claude) to look at.
//
//   node .claude/skills/verify-ui/scripts/verify-ui.mjs                   # every page
//   node .claude/skills/verify-ui/scripts/verify-ui.mjs dashboard repo    # some of them
//   node .claude/skills/verify-ui/scripts/verify-ui.mjs /w/github/gh-new  # any path
//   ... --no-build                                                        # keep the last web build
//
// Builds web/, starts its own gocov-preview on a free port and stops it again.
// Node 22+ (global WebSocket), no dependencies. CHROME overrides the browser.
import { execFileSync, spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = fileURLToPath(new URL("../../../..", import.meta.url));
const CHROME = process.env.CHROME ?? "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";

const firstLink = (pattern) =>
  `[...document.querySelectorAll('a')].map(a => a.getAttribute('href')).find(h => ${pattern}.test(h || ''))`;

// `as` is the seeded sign-in (cmd/gocov-preview); pages without one are seen
// signed out. `find` picks the address from a link on the page `from`.
const REPO = "/repos/bitbucket/acme/widgets";
const PAGES = [
  { name: "login", path: "/login" },
  { name: "components", as: "bitbucket", path: "/_components" },
  { name: "dashboard", as: "bitbucket", path: "/w/bitbucket/acme" },
  { name: "repo", as: "bitbucket", path: REPO },
  { name: "upload", as: "bitbucket", from: REPO, find: firstLink("/^\\/uploads\\/\\d+$/") },
  { name: "source", as: "bitbucket", from: "upload", find: firstLink("/^\\/uploads\\/\\d+\\/files\\//") },
  { name: "repo-settings", as: "bitbucket", path: "/repo-settings/bitbucket/acme/widgets" },
  { name: "workspace-settings", as: "bitbucket", path: "/workspace-settings/bitbucket/acme" },
  { name: "onboarding", as: "bitbucket", path: "/onboarding" },
  { name: "setup", as: "github", path: "/w/github/gh-connected" },
  { name: "reporting-broken", as: "github", path: "/workspace-settings/github/gh-broken" },
];
const VARIANTS = [
  { name: "desktop-light", width: 1280, height: 900, scheme: "light" },
  { name: "desktop-dark", width: 1280, height: 900, scheme: "dark" },
  { name: "phone-light", width: 390, height: 844, scheme: "light" },
  { name: "phone-dark", width: 390, height: 844, scheme: "dark" },
];

const args = process.argv.slice(2);
const build = !args.includes("--no-build");
const wanted = args.filter((a) => a !== "--no-build");
const pages = wanted.length === 0 ? PAGES : wanted.map((w) => {
  if (w.startsWith("/")) {
    const as = /^\/[^/]+\/github\//.test(w) ? "github" : "bitbucket";
    return { name: w.replace(/[^\w.-]+/g, "_").replace(/^_/, "") || "home", as, path: w };
  }
  const page = PAGES.find((p) => p.name === w);
  if (!page) {
    console.error(`verify-ui: no page "${w}"; have: ${PAGES.map((p) => p.name).join(", ")}, or a /path`);
    process.exit(2);
  }
  return page;
});

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(what, ms, check) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(100)) {
    const got = await check();
    if (got) return got;
  }
  throw new Error(`timed out waiting for ${what}`);
}
const freePort = () =>
  new Promise((resolve, reject) => {
    const s = createServer();
    s.on("error", reject);
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
  });

/** One DevTools connection; every tab is a session on it. */
async function connect(url) {
  const ws = new WebSocket(url);
  await new Promise((resolve, reject) => {
    ws.addEventListener("open", resolve, { once: true });
    ws.addEventListener("error", () => reject(new Error("cannot reach Chrome")), { once: true });
  });
  let seq = 0;
  const pending = new Map();
  const listeners = new Map();
  ws.addEventListener("message", (e) => {
    const msg = JSON.parse(e.data);
    if (!msg.id) return listeners.get(msg.sessionId)?.(msg.method, msg.params);
    const call = pending.get(msg.id);
    pending.delete(msg.id);
    if (msg.error) call?.reject(new Error(msg.error.message));
    else call?.resolve(msg.result);
  });
  ws.addEventListener("close", () => {
    for (const call of pending.values()) call.reject(new Error("Chrome went away"));
    pending.clear();
  });
  const send = (method, params = {}, sessionId) =>
    new Promise((resolve, reject) => {
      pending.set(++seq, { resolve, reject });
      ws.send(JSON.stringify({ id: seq, method, params, sessionId }));
    });
  return { send, listen: (sessionId, fn) => listeners.set(sessionId, fn), close: () => ws.close() };
}

/** Visits every page in one variant, in a browser context (cookies) of its own. */
async function visit(cdp, base, out, variant) {
  const { browserContextId } = await cdp.send("Target.createBrowserContext");
  const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank", browserContextId });
  const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
  const send = (method, params) => cdp.send(method, params, sessionId);

  let problems = [];
  let loaded = false;
  let lastActivity = 0;
  const inflight = new Map();
  cdp.listen(sessionId, (method, p) => {
    if (method === "Page.loadEventFired") loaded = true;
    if (method === "Runtime.exceptionThrown")
      problems.push(`exception: ${p.exceptionDetails.exception?.description ?? p.exceptionDetails.text}`);
    if (method === "Runtime.consoleAPICalled" && (p.type === "error" || p.type === "warning"))
      problems.push(`console.${p.type}: ${p.args.map((a) => a.value ?? a.description ?? a.type).join(" ")}`);
    // Failed requests are reported below, with their status.
    if (method === "Log.entryAdded" && p.entry.level === "error" && p.entry.source !== "network")
      problems.push(`browser: ${p.entry.text}`);
    if (!method.startsWith("Network.")) return;
    lastActivity = Date.now();
    if (method === "Network.requestWillBeSent") inflight.set(p.requestId, p.request.url);
    if (method === "Network.responseReceived" && p.response.status >= 400)
      problems.push(`HTTP ${p.response.status}: ${p.response.url.replace(base, "")}`);
    if (method === "Network.loadingFailed" && !p.canceled)
      problems.push(`request failed (${p.errorText}): ${(inflight.get(p.requestId) ?? "?").replace(base, "")}`);
    if (method === "Network.loadingFinished" || method === "Network.loadingFailed") inflight.delete(p.requestId);
  });
  for (const domain of ["Page", "Runtime", "Log", "Network"]) await send(`${domain}.enable`);
  await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: variant.scheme }] });
  await send("Emulation.setDeviceMetricsOverride", {
    width: variant.width, height: variant.height, deviceScaleFactor: 1, mobile: false,
  });

  const evaluate = async (expression) => {
    const r = await send("Runtime.evaluate", { expression, returnByValue: true });
    if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description ?? "evaluate failed");
    return r.result.value;
  };
  async function go(path) {
    loaded = false;
    inflight.clear();
    const { errorText } = await send("Page.navigate", { url: base + path });
    if (errorText) throw new Error(`${path}: ${errorText}`);
    await until(`${path} to settle`, 15_000, async () =>
      loaded && inflight.size === 0 && Date.now() - lastActivity > 400 &&
      (await evaluate("(document.querySelector('main') ?? document.body).innerText.trim().length > 0")));
  }

  const results = [];
  const found = new Map();
  let signedInAs;
  async function address(page) {
    if (page.path) return page.path;
    if (!found.has(page.name)) {
      const from = PAGES.find((p) => p.name === page.from);
      await go(from ? await address(from) : page.from);
      const path = await evaluate(page.find);
      if (!path) throw new Error(`no link to the ${page.name} page on ${page.from}`);
      found.set(page.name, path);
    }
    return found.get(page.name);
  }
  // Signed-out pages first: a context cannot be signed out by asking for less.
  const order = [...pages].sort((a, b) => (a.as ?? "").localeCompare(b.as ?? ""));
  for (const page of order) {
    problems = [];
    let path = page.path;
    let file;
    try {
      if (page.as && page.as !== signedInAs) {
        await go(`/oauth/${page.as}/start?next=%2F`);
        signedInAs = page.as;
      }
      path = await address(page);
      problems = [];
      await go(path);
      const at = await evaluate("location.pathname");
      if (at !== decodeURI(path) && at !== path) problems.push(`landed on ${at} instead`);
      const wide = await evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth");
      if (wide > 0) problems.push(`page is ${wide}px wider than the screen`);
    } catch (err) {
      problems.push(err.message);
    }
    try {
      file = join(out, `${page.name}.${variant.name}.png`);
      const { cssContentSize } = await send("Page.getLayoutMetrics");
      const shot = await send("Page.captureScreenshot", {
        format: "png", captureBeyondViewport: true,
        clip: { x: 0, y: 0, width: variant.width, height: Math.min(Math.ceil(cssContentSize.height), 4000), scale: 1 },
      });
      writeFileSync(file, Buffer.from(shot.data, "base64"));
    } catch (err) {
      problems.push(`no screenshot: ${err.message}`);
      file = undefined;
    }
    results.push({ page: page.name, path, variant: variant.name, file, problems: [...new Set(problems)] });
  }
  return results;
}

const work = mkdtempSync(join(tmpdir(), "gocov-verify-ui-"));
const out = join(work, "shots");
mkdirSync(out);
const children = [];
let failed = true;
try {
  if (!existsSync(CHROME)) throw new Error(`no Chrome at ${CHROME}; set CHROME`);
  if (build) {
    if (!existsSync(join(ROOT, "web/node_modules"))) throw new Error("web/node_modules is missing; run: npm --prefix web ci");
    execFileSync("npm", ["-s", "--prefix", "web", "run", "build"], { cwd: ROOT, stdio: ["ignore", "ignore", "inherit"] });
  } else if (!existsSync(join(ROOT, "internal/webui/dist/index.html"))) {
    throw new Error("there is no web build to keep; run without --no-build");
  }
  // A built binary rather than `go run`, whose child outlives a kill.
  const server = join(work, "gocov-preview");
  execFileSync("go", ["build", "-o", server, "./cmd/gocov-preview"], { cwd: ROOT, stdio: "inherit" });

  const port = await freePort();
  const base = `http://localhost:${port}`;
  let log = "";
  const preview = spawn(server, { env: { ...process.env, PORT: String(port), GOCOV_PREVIEW_AUTH: "1" } });
  children.push(preview);
  for (const s of [preview.stdout, preview.stderr]) s.on("data", (d) => (log += d));
  await until("gocov-preview to answer", 15_000, () => {
    if (preview.exitCode !== null) throw new Error(`gocov-preview exited:\n${log}`);
    return fetch(`${base}/login`).then((r) => r.ok, () => false);
  });

  const profile = join(work, "chrome");
  const chrome = spawn(CHROME, [
    "--headless=new", "--remote-debugging-port=0", `--user-data-dir=${profile}`, "--hide-scrollbars",
    "--force-color-profile=srgb", "--no-first-run", "--no-default-browser-check", "about:blank",
  ], { stdio: "ignore" });
  children.push(chrome);
  const endpoint = await until("Chrome to start", 20_000, () => {
    if (chrome.exitCode !== null) throw new Error("Chrome exited at once");
    const f = join(profile, "DevToolsActivePort");
    const [p, path] = existsSync(f) ? readFileSync(f, "utf8").split("\n") : [];
    return path && `ws://127.0.0.1:${p}${path}`;
  });
  const cdp = await connect(endpoint);
  const results = (await Promise.all(VARIANTS.map((v) => visit(cdp, base, out, v)))).flat();
  cdp.close();

  const bad = results.filter((r) => r.problems.length > 0);
  for (const page of pages) {
    const mine = results.filter((r) => r.page === page.name);
    console.log(`${mine.some((r) => r.problems.length) ? "FAIL" : "ok  "} ${page.name}  ${mine[0].path ?? ""}`);
    for (const r of mine) for (const p of r.problems) console.log(`       ${r.variant}: ${p}`);
  }
  console.log(`\nverify-ui: ${results.length - bad.length} of ${results.length} views clean; screenshots in ${out}`);
  failed = bad.length > 0;
} catch (err) {
  console.error(`verify-ui: ${err.message}`);
} finally {
  await Promise.all(children.map((c) => c.exitCode ?? new Promise((r) => { c.once("exit", r); c.kill(); })));
  // Only the screenshots are worth keeping.
  for (const junk of ["chrome", "gocov-preview"])
    rmSync(join(work, junk), { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
}
process.exitCode = failed ? 1 : 0;
