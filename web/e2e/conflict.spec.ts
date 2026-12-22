// Two writers, one file. quire never auto-merges (DESIGN.md): a save whose
// base sha is stale gets a 409, autosave freezes, and the user picks
// keep-mine or take-disk explicitly.
//
// This is the path the save machinery is most easily broken by, and the one
// where getting it wrong destroys someone's writing rather than merely
// showing something stale.
import { expect, test } from "@playwright/test";
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

const VAULT = "../tmp/e2e-data/vault";

function writeOnDisk(rel: string, body: string) {
  const full = join(VAULT, rel);
  mkdirSync(dirname(full), { recursive: true });
  writeFileSync(full, body);
}
const readOnDisk = (rel: string) => readFileSync(join(VAULT, rel), "utf8");

test.describe.configure({ mode: "serial" });

/** Opens the editor on a fresh doc and types into it. */
async function editorWith(page: import("@playwright/test").Page, rel: string, typed: string) {
  await page.goto(`/doc/${rel}`);
  // A file written a moment ago is indexed asynchronously; wait for the
  // document to render before trying to edit it.
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  await page.keyboard.press("e"); // read → edit
  const editor = page.locator(".cm-content");
  await expect(editor).toBeVisible();
  await editor.click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type(typed);
  return editor;
}

test("keep mine overwrites the disk version", async ({ page }) => {
  const rel = "notes/conflict-keep.md";
  writeOnDisk(rel, "# Conflict Keep\n\nbase\n");
  await page.goto(`/doc/${rel}`);
  await expect(page.getByText("base")).toBeVisible();

  const editor = await editorWith(page, rel, "# Conflict Keep\n\nmine\n");
  await expect(editor).toContainText("mine");

  // Someone else rewrites the file while the editor holds unsaved text.
  writeOnDisk(rel, "# Conflict Keep\n\ntheirs\n");
  await page.waitForTimeout(1200); // let the watcher publish

  await page.keyboard.press("ControlOrMeta+s");
  await expect(page.getByText("This file changed on disk while you were editing.")).toBeVisible();

  // Clicking the button blurs the editor. That used to fire an ordinary save
  // carrying the same stale base sha, which conflicted again and swallowed
  // the choice — so this click is the regression, not just a step.
  await page.getByRole("button", { name: "Keep mine" }).click();
  await expect(page.getByText("This file changed on disk while you were editing.")).toHaveCount(0);

  await expect.poll(() => readOnDisk(rel)).toContain("mine");
});

test("take disk abandons the local edit", async ({ page }) => {
  const rel = "notes/conflict-take.md";
  writeOnDisk(rel, "# Conflict Take\n\nbase\n");

  await editorWith(page, rel, "# Conflict Take\n\nmine\n");
  writeOnDisk(rel, "# Conflict Take\n\ntheirs\n");
  await page.waitForTimeout(1200);

  await page.keyboard.press("ControlOrMeta+s");
  await expect(page.getByText("This file changed on disk while you were editing.")).toBeVisible();

  await page.getByRole("button", { name: "Take disk" }).click();
  await expect(page.getByText("This file changed on disk while you were editing.")).toHaveCount(0);

  // The disk version wins, and the editor now holds it — so a later save
  // cannot resurrect the abandoned text.
  await expect.poll(() => readOnDisk(rel)).toContain("theirs");
  await expect(page.locator(".cm-content")).toContainText("theirs");
});

test("a property edit during a conflict is refused and keeps the draft", async ({ page }) => {
  const rel = "notes/conflict-tag.md";
  writeOnDisk(rel, "# Conflict Tag\n\nbase\n");
  await editorWith(page, rel, "# Conflict Tag\n\nmy draft\n");
  writeOnDisk(rel, "# Conflict Tag\n\ntheirs\n");
  await page.waitForTimeout(1200);
  await page.keyboard.press("ControlOrMeta+s");
  await expect(page.getByText("This file changed on disk while you were editing.")).toBeVisible();

  await page.getByLabel("Add tag to this document").click();
  await page.getByLabel("Search tags").fill("urgent");
  await page.keyboard.press("Enter");

  await expect(page.getByText(/choose which version to keep/)).toBeVisible();
  await expect(page.locator(".cm-content")).toContainText("my draft");
  expect(readOnDisk(rel)).not.toContain("urgent");
});

test("a delete does not take a version saved since the dialog opened", async ({ page }) => {
  const rel = "notes/conflict-delete.md";
  writeOnDisk(rel, "# Conflict Delete\n\nbase\n");
  await page.goto(`/doc/${rel}`);
  await expect(page.getByText("base")).toBeVisible();
  await page.getByLabel("Document actions").click();
  await page.getByRole("button", { name: /delete/i }).click();
  await expect(page.getByRole("heading", { name: /delete conflict delete\?/i })).toBeVisible();

  writeOnDisk(rel, "# Conflict Delete\n\nnewer\n");
  await page.waitForTimeout(1200);
  await page.getByRole("button", { name: "Delete", exact: true }).click();

  await expect(page.getByText(/changed since you opened it/)).toBeVisible();
  expect(readOnDisk(rel)).toContain("newer");
});

test("undoing back to the saved text shows what was saved meanwhile", async ({ page }) => {
  const rel = "notes/conflict-undo.md";
  writeOnDisk(rel, "# Conflict Undo\n\nbase\n");
  await page.goto(`/doc/${rel}`);
  await expect(page.getByText("base")).toBeVisible();
  await page.keyboard.press("e");
  const editor = page.locator(".cm-content");
  await editor.click();
  // Hold autosave off by keeping the buffer changing until the other write
  // has reached this page.
  await page.keyboard.type("x");
  writeOnDisk(rel, "# Conflict Undo\n\ntheirs\n");
  for (let i = 0; i < 6; i++) {
    await page.waitForTimeout(250);
    await page.keyboard.type("y");
    await page.keyboard.press("Backspace");
  }
  await page.keyboard.press("Backspace");
  await expect(editor).toContainText("theirs");
  await expect(editor).not.toContainText("base");
});

test("unsaved text stays when the note's folder is moved away", async ({ page }) => {
  const rel = "notes/conflict-dir/draft.md";
  writeOnDisk(rel, "# Conflict Draft\n\nbase\n");
  await page.goto(`/doc/${rel}`);
  await expect(page.getByText("base")).toBeVisible();
  await page.keyboard.press("e");
  const editor = page.locator(".cm-content");
  await editor.click();
  await page.keyboard.type("only here ");
  renameSync(join(VAULT, "notes/conflict-dir"), join(VAULT, "notes/conflict-dir-moved"));

  await expect(page.getByText(/was moved or deleted/)).toBeVisible();
  await page.waitForTimeout(2500); // past the autosave
  await expect(editor).toContainText("only here");
});

test("a frontmatter block typed into the body is written once", async ({ page }) => {
  const rel = "notes/conflict-block.md";
  // Long enough not to rank for a one-word overlap in the semantic spec.
  const body = "Gardeners prune old apple trees in late winter, before the buds swell";
  writeOnDisk(rel, `${body}\n`);
  await page.goto(`/doc/${rel}`);
  await expect(page.getByText(body)).toBeVisible();
  await page.keyboard.press("e");
  const editor = page.locator(".cm-content");
  await editor.click();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.type(`---\nkeep: this\n---\n${body}`);
  await page.keyboard.press("ControlOrMeta+s");
  await expect.poll(() => readOnDisk(rel)).toContain("keep: this");
  await page.waitForTimeout(500);
  await page.keyboard.press("ControlOrMeta+End");
  await page.keyboard.type(" more");
  await page.keyboard.press("ControlOrMeta+s");
  await expect.poll(() => readOnDisk(rel)).toContain(`${body} more`);
  expect(readOnDisk(rel).match(/keep: this/g)).toHaveLength(1);
});

test("a rename during a conflict is refused and keeps the draft", async ({ page }) => {
  const rel = "notes/conflict-rename.md";
  writeOnDisk(rel, "# Conflict Rename\n\nbase\n");
  await editorWith(page, rel, "# Conflict Rename\n\nmy draft\n");
  writeOnDisk(rel, "# Conflict Rename\n\ntheirs\n");
  await page.waitForTimeout(1200);
  await page.keyboard.press("ControlOrMeta+s");
  await expect(page.getByText("This file changed on disk while you were editing.")).toBeVisible();

  await page.getByLabel("Document actions").click();
  await page.getByRole("button", { name: /rename/i }).click();
  await page.getByLabel("New path").fill("notes/conflict-renamed.md");
  await page.keyboard.press("Enter");

  await expect(page.getByText(/choose which version to keep/)).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.locator(".cm-content")).toContainText("my draft");
  expect(readOnDisk(rel)).toContain("theirs");
});
