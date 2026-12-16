// quire on a phone: the installed iPhone PWA is a daily surface, and its
// failures were all layout — things off the edge of the screen, targets too
// small for a thumb, chrome over the keyboard. Each test here runs at an
// iPhone's size with touch emulation and pins one of them.
//
// Chromium's emulation is not iOS: safe-area insets are zero and there is
// no soft keyboard, so the inset and keyboard behaviour is checked by
// reading the CSS rather than by looking at a device.
import { expect, test, type Page } from "@playwright/test";

test.use({
  viewport: { width: 390, height: 664 },
  hasTouch: true,
  isMobile: true,
});

/** The element's box, which must exist. */
async function box(page: Page, locator: ReturnType<Page["locator"]>) {
  const rect = await locator.boundingBox();
  expect(rect).not.toBeNull();
  return rect!;
}

test("the menu drawer scrolls, so Settings is always reachable", async ({
  page,
}) => {
  await page.goto("/today");
  await page.getByRole("button", { name: "Open menu" }).click();
  const menu = page.getByRole("navigation", { name: "Menu" });
  const settings = menu.getByRole("link", { name: "Settings" });
  // The list is taller than a 664px screen: the link starts out of view but
  // scrolls into it, rather than being clipped off the bottom.
  await settings.scrollIntoViewIfNeeded();
  const rect = await box(page, settings);
  expect(rect.y + rect.height).toBeLessThanOrEqual(664);
  await settings.tap();
  await expect(page).toHaveURL(/\/settings$/);
});

test("the menu button is a thumb-sized target", async ({ page }) => {
  await page.goto("/today");
  const button = page.getByRole("button", { name: "Open menu" });
  // The visual button stays small; the hit area around it is 44px.
  const hit = await button.evaluate((element) => {
    const before = getComputedStyle(element, "::before");
    return { width: before.width, height: before.height };
  });
  expect(hit).toEqual({ width: "44px", height: "44px" });
});

test("quick capture has a Save button and offers the photo library", async ({
  page,
}) => {
  await page.goto("/today");
  await page.getByRole("button", { name: "Quick capture" }).tap();
  const input = page.getByLabel("New task text");
  // 16px: iOS zooms the page into any field smaller than that.
  expect(await input.evaluate((el) => getComputedStyle(el).fontSize)).toBe(
    "16px",
  );
  // No capture attribute, so iOS offers Photo Library as well as the camera.
  const picker = page.locator('input[type="file"]');
  expect(await picker.getAttribute("capture")).toBeNull();

  // Saving without the Enter key, as after a chip tap closes the keyboard.
  const save = page.getByRole("button", { name: "Save", exact: true });
  await expect(save).toBeDisabled();
  await input.fill("call the plumber back");
  await page.getByRole("button", { name: "tomorrow", exact: true }).tap();
  const rect = await box(page, save);
  expect(rect.height).toBeGreaterThanOrEqual(44);
  await save.tap();
  await expect(input).toHaveCount(0);
  await expect
    .poll(async () =>
      (await page.request.get("/api/v1/tasks?view=upcoming")).text(),
    )
    .toContain("call the plumber back");
});

test("a note with a photo stays a note", async ({ page }) => {
  await page.goto("/today");
  await page.getByRole("button", { name: "Quick capture" }).tap();
  await page.getByRole("button", { name: "note", exact: true }).tap();
  await page.locator('input[type="file"]').setInputFiles({
    name: "whiteboard.png",
    mimeType: "image/png",
    // A 1×1 PNG.
    buffer: Buffer.from(
      "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==",
      "base64",
    ),
  });
  await page.getByLabel("New task text").fill("sketch from the offsite");
  await page.getByRole("button", { name: "Save", exact: true }).tap();
  await expect(page.getByLabel("New task text")).toHaveCount(0);
  const inbox = await (await page.request.get("/api/v1/tasks?view=inbox")).text();
  expect(inbox).not.toContain("sketch from the offsite");
});

/** A note holding open tasks, created through the API; returns its path. */
async function seedTasks(page: Page, title: string, lines: string[]) {
  const res = await page.request.post("/api/v1/documents", {
    data: {
      type: "note",
      title,
      markdown: `# ${title}\n\n${lines.map((line) => `- [ ] ${line}`).join("\n")}\n`,
    },
  });
  return (await res.json()).data.path as string;
}

test("inbox rows keep their text, and a tap opens thumb-sized actions", async ({
  page,
}) => {
  await seedTasks(page, "Phone Triage", [
    "phone-triage-one reply to the landlord about the lease renewal",
    "phone-triage-two book the winter tyre swap",
  ]);
  await page.goto("/inbox");
  const row = page.getByRole("listitem").filter({ hasText: "phone-triage-one" });
  await expect(row).toBeVisible();
  // The desktop key hint is not for a phone.
  await expect(page.getByText("Select with j/k")).toBeHidden();
  // Nothing is selected until a tap: no actions are waiting under the thumb.
  await expect(page.getByRole("group", { name: /^Actions:/ })).toHaveCount(0);
  // The text has the row to itself, not ~50px beside eight buttons.
  const text = row.getByText("phone-triage-one", { exact: false });
  expect((await box(page, text)).width).toBeGreaterThan(200);

  await text.tap();
  const actions = row.getByRole("group", { name: /^Actions:/ });
  await expect(actions).toBeVisible();
  const today = actions.getByRole("button", { name: /^Due today:/ });
  expect((await box(page, today)).height).toBeGreaterThanOrEqual(44);
  await expect(actions.getByRole("link", { name: /^Open / })).toBeVisible();
  await today.tap();
  await expect(row).toHaveCount(0);
});

test("outside the inbox a tapped task offers Snooze and its note", async ({
  page,
}) => {
  const day = new Date();
  const iso = `${day.getFullYear()}-${String(day.getMonth() + 1).padStart(2, "0")}-${String(day.getDate()).padStart(2, "0")}`;
  await seedTasks(page, "Phone Today", [`phone-today-task water the plants 📅 ${iso}`]);
  await page.goto("/tasks/today");
  const row = page.getByRole("listitem").filter({ hasText: "phone-today-task" });
  // A 44px target for the checkbox, around the 14px box.
  const label = row.locator("label").first();
  const hit = await box(page, label);
  expect(hit.width).toBeGreaterThanOrEqual(44);
  expect(hit.height).toBeGreaterThanOrEqual(44);

  await row.getByText("phone-today-task", { exact: false }).tap();
  await expect(row.getByRole("button", { name: /^Snooze:/ })).toBeVisible();
  await row.getByRole("link", { name: "Open Phone Today" }).tap();
  await expect(page).toHaveURL(/phone-today/);
});
