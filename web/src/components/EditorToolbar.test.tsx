// The toolbar's task form edits a task line's markers. Its fields are typed
// into, so they must hold what was typed until Apply.
import { describe, expect, test } from "bun:test";
import { fireEvent, render } from "@testing-library/react";
import { TaskDetails } from "./EditorToolbar.tsx";
import { parseTaskLine, type TaskLine } from "../lib/taskLine.ts";

describe("TaskDetails repeat field", () => {
  test("keeps spaces while typing and trims on Apply", () => {
    // Trimming on every keystroke turned "every week" into "everyweek":
    // the space after "every" was gone before the "w" arrived.
    const task = parseTaskLine("- [ ] Water plants")!;
    let applied: TaskLine | null = null;
    const view = render(
      <TaskDetails
        task={task}
        onApply={(next) => (applied = next)}
        onClose={() => {}}
      />,
    );
    const repeat = view.getByLabelText("Repeat") as HTMLInputElement;
    fireEvent.change(repeat, { target: { value: "every " } });
    expect(repeat.value).toBe("every ");
    fireEvent.change(repeat, { target: { value: "every week " } });
    fireEvent.click(view.getByRole("button", { name: "Apply" }));
    expect(applied!.recur).toBe("every week");
    view.unmount();
  });
});
