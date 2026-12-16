// sendCapture routes a capture to the right endpoint. The case worth pinning
// is a note with a photo: it used to fall through to /capture, which mints a
// task, so a thought with a picture turned up in the inbox as a to-do.
import { describe, expect, test } from "bun:test";
import { sendCapture, type CaptureClient } from "./QuickCapture.tsx";

/** A fake client that records which endpoint was called, and with what. */
function recordingClient() {
  const calls: { name: string; args: unknown[] }[] = [];
  const record =
    (name: string, result: unknown) =>
    (...args: unknown[]) => {
      calls.push({ name, args });
      return Promise.resolve(result);
    };
  const client = {
    captureNote: record("captureNote", { path: "daily/today.md" }),
    capture: record("capture", { id: "t1" }),
    createTask: record("createTask", { id: "t2" }),
    uploadAttachment: record("uploadAttachment", {
      path: "attachments/pic.png",
      markdown: "![pic](attachments/pic.png)",
    }),
  } as unknown as CaptureClient;
  return { client, calls };
}

const photo = new File(["x"], "pic.png", { type: "image/png" });

describe("sendCapture", () => {
  test("a note with a photo is prose with the photo embedded, not a task", async () => {
    const { client, calls } = recordingClient();
    await sendCapture(
      { text: "whiteboard after standup", kind: "note", file: photo },
      client,
    );
    expect(calls.map((call) => call.name)).toEqual([
      "uploadAttachment",
      "captureNote",
    ]);
    expect(calls[1]!.args).toEqual([
      "whiteboard after standup ![pic](attachments/pic.png)",
    ]);
  });

  test("a note that is only a photo is just the embed", async () => {
    const { client, calls } = recordingClient();
    await sendCapture({ text: "", kind: "note", file: photo }, client);
    expect(calls[1]!.args).toEqual(["![pic](attachments/pic.png)"]);
  });

  test("a plain note goes straight to the day", async () => {
    const { client, calls } = recordingClient();
    await sendCapture({ text: "an idea", kind: "note", file: null }, client);
    expect(calls).toEqual([{ name: "captureNote", args: ["an idea"] }]);
  });

  test("a task with a photo goes through /capture with its due date", async () => {
    const { client, calls } = recordingClient();
    await sendCapture(
      { text: "fix this", kind: "task", due: "2026-12-17", file: photo },
      client,
    );
    expect(calls).toEqual([
      {
        name: "capture",
        args: [{ file: photo, text: "fix this", due: "2026-12-17" }],
      },
    ]);
  });

  test("a plain task is created directly", async () => {
    const { client, calls } = recordingClient();
    await sendCapture({ text: "buy milk", kind: "task", file: null }, client);
    expect(calls).toEqual([
      { name: "createTask", args: ["buy milk", undefined] },
    ]);
  });
});
