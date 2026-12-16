import { execFileSync } from "node:child_process";
import { userInfo } from "node:os";
import { chromium, firefox, webkit } from "playwright";

export function canLaunchWebKit() {
  if (process.platform !== "darwin") return true;
  if (process.env.CFFIXED_USER_HOME || process.env.HOME !== userInfo().homedir)
    return false;
  try {
    return !!execFileSync(
      "/usr/bin/security",
      ["default-keychain", "-d", "user"],
      { encoding: "utf8" },
    ).trim();
  } catch {
    return false;
  }
}

export async function launchBrowser(name) {
  // In the Linux GitHub container /github/home belongs to the runner,
  // which prevents Firefox starting under the container account.
  const launch = {};
  if (
    name === "firefox" &&
    process.platform === "linux" &&
    process.env.GITHUB_ACTIONS
  ) {
    launch.env = { ...process.env, HOME: userInfo().homedir };
  }
  return { chromium, firefox, webkit }[name].launch(launch);
}
