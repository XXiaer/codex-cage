export const defaultBrowserExecutable = "/usr/bin/firefox-esr";

export async function stopFailedBrowser(child) {
  if (!child.pid) return;
  const stop = signal => {
    try {
      child.kill(signal);
    } catch (error) {
      if (error.code !== "ESRCH") throw error;
    }
  };
  if (child.exitCode === null && child.signalCode === null) {
    const exited = new Promise(resolve => child.once("exit", resolve));
    stop("SIGTERM");
    const force = setTimeout(() => stop("SIGKILL"), 1500);
    try { await exited; } finally { clearTimeout(force); }
  }
}
