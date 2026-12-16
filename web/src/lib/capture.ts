// What a quick capture sends, and where: kept apart from the sheet so the
// routing (task, note, with or without a photo) is testable on its own.
import { api } from "../api/client.ts";
import type { Document, Task } from "../api/types.ts";

export interface CaptureInput {
  text: string;
  kind: "task" | "note";
  due?: string;
  file: File | null;
}

/** The slice of the API client a capture uses; a seam for tests. */
export type CaptureClient = Pick<
  typeof api,
  "captureNote" | "capture" | "createTask" | "uploadAttachment"
>;

/**
 * Files one capture. A task with a photo goes through /capture, which files
 * the photo and mints the task; plain text stays on the cheaper /tasks path.
 * A note is prose in the day, never a task: with a photo, the photo is
 * uploaded first and its embed follows the words on the same line. (It used
 * to fall through to /capture and turn the thought into a checkbox.)
 */
export async function sendCapture(
  input: CaptureInput,
  client: CaptureClient = api,
): Promise<Document | Task> {
  if (input.kind === "note") {
    if (!input.file) return client.captureNote(input.text);
    const upload = await client.uploadAttachment(input.file);
    return client.captureNote(
      input.text ? `${input.text} ${upload.markdown}` : upload.markdown,
    );
  }
  if (input.file) {
    return client.capture({
      file: input.file,
      ...(input.text ? { text: input.text } : {}),
      ...(input.due ? { due: input.due } : {}),
    });
  }
  return client.createTask(input.text, input.due);
}
