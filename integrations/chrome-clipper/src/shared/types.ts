export type ClipMode = "selection" | "full";
export type CaptureResult =
  | {
      ok: true;
      title: string;
      url: string;
      defaultMode: ClipMode;
      selectionMarkdown?: string;
      fullPageMarkdown: string;
    }
  | { ok: false; code: "unclippable_page" | "empty_extraction" };
