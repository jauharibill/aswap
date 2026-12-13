// Screenshot the terminal box of an HTML file with the machine's Chrome at
// 2x. Used by site/capture.py: node site/shot.js <file.html> <out.png>
const path = require("path");
const fs = require("fs");
// Playwright from PLAYWRIGHT_DIR, the global npm root, or /usr/local/lib.
const roots = [process.env.PLAYWRIGHT_DIR, "/usr/local/lib/node_modules", "/opt/homebrew/lib/node_modules"];
try {
  roots.push(require("child_process").execSync("npm root -g").toString().trim());
} catch (e) {}
const dir = roots.filter(Boolean).map((r) => path.join(r, "playwright")).find((d) => fs.existsSync(d));
if (!dir) {
  console.error("playwright not found: npm install -g playwright");
  process.exit(1);
}
const { chromium } = require(dir);

const [, , src, dst] = process.argv;

(async () => {
  const browser = await chromium.launch({ channel: "chrome" });
  // A viewport wider and taller than any terminal, never resized: resizing
  // at a 2x scale makes headless Chrome tile the capture.
  const page = await browser.newPage({ viewport: { width: 2000, height: 1400 }, deviceScaleFactor: 2 });
  await page.goto("file://" + path.resolve(src));
  await page.locator(".term").screenshot({ path: dst });
  await browser.close();
})();
