import { Window } from "happy-dom";

export function mountFixtureDocument(html: string, url = "https://example.com/docs/page"): () => void {
  const window = new Window({ url });
  window.document.write(html);
  const descriptors = Object.fromEntries(["document", "window", "DOMParser"].map((name) => [name, Object.getOwnPropertyDescriptor(globalThis, name)]));
  for (const [name, value] of Object.entries({ document: window.document, window, DOMParser: window.DOMParser })) {
    Object.defineProperty(globalThis, name, { value, configurable: true, writable: true });
  }
  return () => {
    for (const [name, descriptor] of Object.entries(descriptors)) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else Reflect.deleteProperty(globalThis, name);
    }
    window.close();
  };
}

export { indexedDB, IDBKeyRange } from "fake-indexeddb";
