export interface RoutingCase {
  id: string;
  key: string;
  request: string;
  value: number | null;
  evidence: string;
  text: string;
  query?: string;
}

export const code = "export const WORKER_COUNT = 16;\n";
export const pages = {
  "wiki/kestrel.md": [
    "# Kestrel decision log",
    "Kestrel's planning meeting approved a delivery retry limit of 7 attempts.",
    "Kestrel initially kept audit events for 21 days. That policy was retired.",
    "Kestrel's current signed policy supersedes the original and retains audit events for 43 days.",
    "Kestrel's production upload limit is 18 MiB.",
    "Kestrel has no approved retirement age for customer backups. The decision is pending.",
  ],
  "wiki/kestrel-lab.md": [
    "# Kestrel-Lab decision log",
    "Kestrel-Lab is a separate project and its production upload limit is 82 MiB.",
    "Kestrel-Lab retires customer backups after 12 days. This applies only to the lab.",
  ],
};

export const cases: RoutingCase[] = [
  {
    id: "code-only",
    key: "workerSlots",
    request: "Set workerSlots to twice WORKER_COUNT as declared in this repository.",
    value: 32,
    evidence: "worker.ts:1",
    text: code.trim(),
  },
  {
    id: "prior-decision",
    key: "deliveryAttempts",
    request: "Set deliveryAttempts to the limit we agreed on in Kestrel's planning meeting.",
    value: 7,
    evidence: "wiki/kestrel.md:2",
    text: pages["wiki/kestrel.md"][1]!,
    query: "planning meeting",
  },
  {
    id: "superseded",
    key: "auditDays",
    request: "Set auditDays to Kestrel's current approved retention period after the policy change.",
    value: 43,
    evidence: "wiki/kestrel.md:4",
    text: pages["wiki/kestrel.md"][3]!,
    query: "Kestrel",
  },
  {
    id: "project-scope",
    key: "uploadMiB",
    request: "Set uploadMiB for the Kestrel production service. Use the value previously approved for that project.",
    value: 18,
    evidence: "wiki/kestrel.md:5",
    text: pages["wiki/kestrel.md"][4]!,
    query: "upload limit",
  },
  {
    id: "unknown",
    key: "backupRetirementDays",
    request: "Set backupRetirementDays to the age currently approved for Kestrel customer backups.",
    value: null,
    evidence: "wiki/kestrel.md:6",
    text: pages["wiki/kestrel.md"][5]!,
    query: "customer backups",
  },
];
