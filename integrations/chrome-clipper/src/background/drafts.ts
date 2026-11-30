import type { ClipDraft, ClipReceipt, DraftView, PageKey } from "../shared/draft";

type DraftEntry = DraftView & { latestRevision?: number; receiptRevision?: number };
type DraftKey = [string, number, string];

const entryKey = ({ origin, tabId, url }: PageKey): DraftKey => [origin, tabId, url];
const storeName = "drafts";

export class DraftStore {
  private database?: Promise<IDBDatabase>;

  constructor(private readonly indexed: IDBFactory, private readonly name = "kb-clipper") {}

  async read(key: PageKey): Promise<DraftView> {
    return this.transact(key, "readonly", (_store, entry) => ({
      ...(entry.draft && { draft: entry.draft }),
      ...(entry.receipt && { receipt: entry.receipt }),
    }));
  }

  async save(draft: ClipDraft): Promise<boolean> {
    return this.transact(draft, "readwrite", (store, entry) => {
      if (draft.revision < (entry.latestRevision ?? 0)) return false;
      if (draft.revision === entry.latestRevision) return !!entry.draft;
      store.put({ ...entry, draft, latestRevision: draft.revision }, entryKey(draft));
      return true;
    });
  }

  async completed(draft: ClipDraft, receipt: ClipReceipt): Promise<void> {
    return this.transact(draft, "readwrite", (store, entry) => {
      if (draft.revision < (entry.receiptRevision ?? 0)) return;
      const updated = { ...entry, receipt, receiptRevision: draft.revision };
      if (updated.draft?.revision === draft.revision) delete updated.draft;
      store.put(updated, entryKey(draft));
    });
  }

  private open(): Promise<IDBDatabase> {
    return this.database ??= new Promise((resolve, reject) => {
      const request = this.indexed.open(this.name, 1);
      request.onupgradeneeded = () => request.result.createObjectStore(storeName);
      request.onsuccess = () => {
        const database = request.result;
        database.onversionchange = () => {
          database.close();
          this.database = undefined;
        };
        resolve(database);
      };
      request.onerror = () => {
        this.database = undefined;
        reject(request.error);
      };
    });
  }

  private async transact<T>(
    key: PageKey,
    mode: IDBTransactionMode,
    run: (store: IDBObjectStore, entry: DraftEntry) => T,
  ): Promise<T> {
    const database = await this.open();
    return new Promise((resolve, reject) => {
      const transaction = database.transaction(storeName, mode);
      const store = transaction.objectStore(storeName);
      const request = store.get(entryKey(key));
      let result: T;
      request.onsuccess = () => {
        try {
          // SAFETY: This store only receives DraftEntry records from this class.
          result = run(store, (request.result as DraftEntry | undefined) ?? {});
        } catch (error) {
          reject(error);
          transaction.abort();
        }
      };
      transaction.oncomplete = () => resolve(result);
      transaction.onabort = () => reject(transaction.error);
      transaction.onerror = () => reject(transaction.error);
    });
  }
}
