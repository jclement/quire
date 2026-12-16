// Waiting for the app before talking to it with the keyboard.
//
// page.goto resolves on the load event, but the app is not listening yet:
// AuthGate shows a splash until GET /auth/status answers, and the global
// key handler (GlobalKeys) mounts only after that. A key pressed in that
// window goes nowhere. How long the window lasts depends on how busy the
// server is, which is why capture.spec failed only after calendar.spec had
// run: the trace showed `c` sent 47ms after navigation, before the status
// response arrived. A click waits for its target by itself; a key press does
// not, so every spec that presses a key after goto waits here first.
import { expect, type Page } from "@playwright/test";

/** Resolves once the page's own heading has rendered: the shell, its
 *  key handler and the route's data are all in place by then. */
export async function appReady(page: Page): Promise<void> {
  await expect(
    page.getByRole("main").getByRole("heading", { level: 1 }).first(),
  ).toBeVisible();
}
