// Theme state: a three-way System → Light → Dark toggle persisted in
// localStorage. The `.dark` class on <html> is the single switch the CSS keys
// off; index.html applies it pre-paint with the same storage key, so keep the
// two in sync. The browser chrome follows too: theme-color (the iOS status
// bar, which must match the header) and color-scheme (native date pickers
// and scrollbars), so a manual Dark on a light phone is dark all the way up.

export type ThemeSetting = "system" | "light" | "dark";

const STORAGE_KEY = "quire-theme";
const CYCLE: ThemeSetting[] = ["system", "light", "dark"];

export function getThemeSetting(): ThemeSetting {
  const stored = localStorage.getItem(STORAGE_KEY);
  return stored === "light" || stored === "dark" ? stored : "system";
}

export function nextThemeSetting(current: ThemeSetting): ThemeSetting {
  return CYCLE[(CYCLE.indexOf(current) + 1) % CYCLE.length]!;
}

/** The header's colour (--raised in index.css) per scheme: theme-color
 *  must equal it for the status bar and header to read as one strip.
 *  index.html and manifest.webmanifest carry the same values. */
export const THEME_COLOR = { light: "#ffffff", dark: "#1e1f24" } as const;

/**
 * What one `<meta name="theme-color">` should say. index.html has one per
 * scheme (media="(prefers-color-scheme: …)"); following the OS each keeps
 * its own, and with a manual choice both say the chosen one, whichever of
 * them the OS picks.
 */
export function themeColorFor(setting: ThemeSetting, media: string): string {
  if (setting !== "system") return THEME_COLOR[setting];
  return media.includes("dark") ? THEME_COLOR.dark : THEME_COLOR.light;
}

/** The color-scheme a setting asks of the browser's own widgets. */
export function colorSchemeFor(setting: ThemeSetting): string {
  return setting === "system" ? "light dark" : setting;
}

/** Points the theme-color and color-scheme metas at the setting. */
function syncBrowserChrome(setting: ThemeSetting): void {
  for (const meta of document.querySelectorAll<HTMLMetaElement>(
    'meta[name="theme-color"]',
  )) {
    meta.content = themeColorFor(setting, meta.media);
  }
  const scheme = document.querySelector<HTMLMetaElement>(
    'meta[name="color-scheme"]',
  );
  if (scheme) scheme.content = colorSchemeFor(setting);
}

/** Persists the setting and applies the `.dark` class immediately. */
export function applyThemeSetting(setting: ThemeSetting): void {
  if (setting === "system") localStorage.removeItem(STORAGE_KEY);
  else localStorage.setItem(STORAGE_KEY, setting);
  const dark =
    setting === "dark" ||
    (setting === "system" &&
      window.matchMedia("(prefers-color-scheme: dark)").matches);
  document.documentElement.classList.toggle("dark", dark);
  syncBrowserChrome(setting);
}

/** Re-applies "system" when the OS theme changes while the app is open. */
export function watchSystemTheme(): () => void {
  const media = window.matchMedia("(prefers-color-scheme: dark)");
  const onChange = () => {
    if (getThemeSetting() === "system") applyThemeSetting("system");
  };
  media.addEventListener("change", onChange);
  return () => media.removeEventListener("change", onChange);
}
