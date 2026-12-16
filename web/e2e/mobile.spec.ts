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

test("a wide table scrolls in its own box, Edit table sits above it", async ({
  page,
}) => {
  const res = await page.request.post("/api/v1/documents", {
    data: {
      type: "note",
      title: "Phone Wide Table",
      markdown:
        "# Phone Wide Table\n\n" +
        "| Project | Owner | Status | Budget | Start Date | Target Date |\n" +
        "| --- | --- | --- | --- | --- | --- |\n" +
        "| Water reuse pilot | Sarah Chen | In progress | 120000 | 2026-01-05 | 2026-06-30 |\n",
    },
  });
  const path = (await res.json()).data.path as string;
  await page.goto(`/doc/${path}`);
  const table = page.getByRole("table");
  await expect(table).toBeVisible();
  // The page itself never scrolls sideways.
  const overflow = await page.evaluate(() => {
    const main = document.querySelector("main")!;
    return main.scrollWidth - main.clientWidth;
  });
  expect(overflow).toBeLessThanOrEqual(0);
  // The button is in a row of its own, not over the header cells.
  const button = await box(page, page.getByRole("button", { name: "Edit table" }));
  const header = await box(page, table.getByRole("columnheader").first());
  expect(button.y + button.height).toBeLessThanOrEqual(header.y);
});

test("editing a long note keeps Done and the toolbar on screen", async ({
  page,
}) => {
  const body = Array.from({ length: 150 }, (_, i) => `line ${i + 1}`).join("\n");
  const res = await page.request.post("/api/v1/documents", {
    data: { type: "note", title: "Phone Long Edit", markdown: `# Phone Long Edit\n\n${body}\n` },
  });
  const path = (await res.json()).data.path as string;
  await page.goto(`/doc/${path}?edit=true`);
  const toolbar = page.getByRole("toolbar", { name: "Editor tools" });
  await expect(toolbar).toBeVisible();
  await page.locator("main").evaluate((main) => main.scrollBy(0, 2000));
  const done = page.getByRole("button", { name: "Done", exact: true });
  const doneBox = await box(page, done);
  const toolbarBox = await box(page, toolbar);
  expect(doneBox.y).toBeGreaterThanOrEqual(0);
  expect(toolbarBox.y).toBeGreaterThanOrEqual(0);
  expect(doneBox.height).toBeGreaterThanOrEqual(44);
  // A toolbar button is a thumb-sized target.
  const heading = await box(page, toolbar.getByRole("button", { name: "Heading" }));
  expect(heading.height).toBeGreaterThanOrEqual(44);
  await done.tap();
  await expect(toolbar).toHaveCount(0);
});

test("a checkbox in a rendered note has a thumb-sized target", async ({
  page,
}) => {
  const res = await page.request.post("/api/v1/documents", {
    data: {
      type: "note",
      title: "Phone Checkbox",
      markdown: "# Phone Checkbox\n\n- [ ] phone-checkbox renew the passport\n",
    },
  });
  const path = (await res.json()).data.path as string;
  await page.goto(`/doc/${path}`);
  const checkbox = page.getByRole("checkbox", { name: /phone-checkbox/ });
  await expect(checkbox).toBeVisible();
  // The label (box plus its margin) overhung by 15px on every side.
  const hit = await checkbox.evaluate((input) => {
    const before = getComputedStyle(input.parentElement!, "::before");
    return [parseFloat(before.width), parseFloat(before.height)];
  });
  expect(hit[0]).toBeGreaterThanOrEqual(44);
  expect(hit[1]).toBeGreaterThanOrEqual(44);
});

test("a quick swipe across the projects board scrolls it, not a card", async ({
  page,
}) => {
  const res = await page.request.post("/api/v1/documents", {
    data: {
      type: "project",
      title: "Phone Swipe Project",
      markdown: "---\nstatus: active\n---\n# Phone Swipe Project\n",
    },
  });
  const path = (await res.json()).data.path as string;
  await page.goto("/browse/project");
  await page.getByRole("button", { name: "Board" }).tap();
  const board = page.getByRole("region", { name: "Projects board" });
  const card = board.getByRole("link", { name: "Phone Swipe Project" });
  await expect(card).toBeVisible();
  const start = await box(page, card);

  // A real touch swipe, through CDP: a finger down on the card and straight
  // across to the left, with no pause to pick the card up.
  const cdp = await page.context().newCDPSession(page);
  const x = start.x + start.width / 2;
  const y = start.y + start.height / 2;
  const touch = (type: string, dx: number) =>
    cdp.send("Input.dispatchTouchEvent", {
      type,
      touchPoints: type === "touchEnd" ? [] : [{ x: x + dx, y }],
    });
  await touch("touchStart", 0);
  for (let dx = -20; dx >= -200; dx -= 20) await touch("touchMove", dx);
  // Mid-swipe, no card is being carried (dnd-kit marks a lifted card
  // aria-pressed).
  await expect(
    page.locator("[aria-roledescription][aria-pressed='true']"),
  ).toHaveCount(0);
  await touch("touchEnd", -200);
  const doc = await (await page.request.get(`/api/v1/documents/${path}`)).json();
  expect(doc.data.frontmatter.status).toBe("active");
});

test("a person's open tasks are under the note on a phone", async ({ page }) => {
  const person = await page.request.post("/api/v1/documents", {
    data: { type: "person", title: "Phone Rail Person", markdown: "# Phone Rail Person\n" },
  });
  const path = (await person.json()).data.path as string;
  await seedTasks(page, "Phone Rail Note", [
    "phone-rail-task send [[Phone Rail Person]] the deck",
  ]);
  await page.goto(`/doc/${path}`);
  // The rail is hidden below lg; its sections fold under the note instead.
  const summary = page.locator("summary", { hasText: "Open tasks" });
  await expect(summary).toBeVisible();
  expect((await box(page, summary)).height).toBeGreaterThanOrEqual(44);
  const task = page.getByRole("link", { name: /phone-rail-task/ });
  await expect(task).toBeHidden();
  await summary.tap();
  await expect(task).toBeVisible();
});
