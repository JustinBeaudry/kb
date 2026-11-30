import { extractFromDocument } from "./extract";
import type { CaptureResult } from "../shared/types";

function capture(): CaptureResult {
  const selection = window.getSelection();
  let fragment: DocumentFragment | undefined;
  if (selection && !selection.isCollapsed) {
    fragment = document.createDocumentFragment();
    for (let rangeIndex = 0; rangeIndex < selection.rangeCount; rangeIndex += 1) {
      fragment.append(selection.getRangeAt(rangeIndex).cloneContents());
    }
  }
  return extractFromDocument(document, location.href, fragment);
}

// The build retrieves and clears this one-shot slot in the isolated world.
Object.assign(globalThis, { __kbClipperCapture: capture() });
