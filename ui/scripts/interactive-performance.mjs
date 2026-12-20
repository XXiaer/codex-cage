// Local performance checks use the same Playwright installation and
// CAGE_TEST_BROWSER settings as the individual workbench smoke tests.
import { createServer } from "vite";
import { execFile } from "node:child_process";
import { promisify } from "node:util";

const run = promisify(execFile);
const server = await createServer({ server: { host: "127.0.0.1", port: 0 }, logLevel: "error" });
try {
  await server.listen();
  const env = { ...process.env, CAGE_UI_URL: server.resolvedUrls.local[0].replace(/\/$/, "") };
  for (const script of ["account-browser-switch", "desktop-idle", "terminal-history"]) {
    const { stdout } = await run(process.execPath, ["scripts/" + script + "-smoke.mjs"], { env });
    process.stdout.write(stdout);
  }
} finally {
  await server.close();
}
