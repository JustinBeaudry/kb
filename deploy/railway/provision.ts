type ServiceName = "api" | "worker" | "graph";
type Variables = Record<string, string>;

interface TemplateService {
  name: ServiceName;
  image: string;
  healthcheck: "/livez";
  variables: Variables;
  publicPort?: number;
  volumeMount?: "/data";
}

const digest = /^[a-z0-9][a-z0-9._/:@-]*@sha256:[a-f0-9]{64}$/;
const installationID = "${{RAILWAY_PROJECT_ID}}";
const graphSecret = '${{secret(64, "0123456789abcdef")}}';
const maintenanceSecret = '${{secret(64, "0123456789abcdef")}}';
const retrievalSecret = '${{secret(64, "0123456789abcdef")}}';
const journalKey = '${{secret(43, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/")}}=';

function storageRole(prefix: string, bucket: string): Variables {
  return {
    [`${prefix}_ENDPOINT`]: "${{" + bucket + ".ENDPOINT}}",
    [`${prefix}_BUCKET`]: "${{" + bucket + ".BUCKET}}",
    [`${prefix}_REGION`]: "${{" + bucket + ".REGION}}",
    [`${prefix}_ACCESS_KEY_CONTENTS`]: "${{" + bucket + ".ACCESS_KEY_ID}}",
    [`${prefix}_SECRET_KEY_CONTENTS`]: "${{" + bucket + ".SECRET_ACCESS_KEY}}",
    [`${prefix}_ADDRESSING_STYLE`]: "virtual",
  };
}

export function templateTopology(images: Record<ServiceName, string>) {
  for (const image of [images.api, images.worker, images.graph]) {
    if (!digest.test(image)) throw new Error("Provide an immutable OCI digest for each service");
  }
  const common = {
    KB_GRAPH_USER: "neo4j",
    KB_GRAPH_DATABASE: "neo4j",
    ...storageRole("KB_S3", "evidence"),
    ...storageRole("KB_JOURNAL", "journal"),
    KB_JOURNAL_NAMESPACE: `${installationID}-journal`,
    KB_JOURNAL_PREFIX: "deletions",
    KB_JOURNAL_KEY_ID: "journal-1",
  };
  const application = {
    ...common,
    KB_GRAPH_URI: "bolt://${{graph.RAILWAY_PRIVATE_DOMAIN}}:7687",
    KB_MAINTENANCE_ENDPOINT: "http://${{graph.RAILWAY_PRIVATE_DOMAIN}}:8091",
    KB_GRAPH_SECRET_CONTENTS: "${{graph.KB_GRAPH_SECRET_CONTENTS}}",
    KB_MAINTENANCE_SECRET_CONTENTS: "${{graph.KB_MAINTENANCE_SECRET_CONTENTS}}",
    KB_JOURNAL_KEYRING_CONTENTS: "${{graph.KB_JOURNAL_KEYRING_CONTENTS}}",
  };
  const services: TemplateService[] = [
    {
      name: "api", image: images.api, healthcheck: "/livez", publicPort: 8080,
      variables: {
        ...application,
        PORT: "8080", KB_LISTEN: "[::]:8080", KB_INGRESS_TRANSPORT: "railway-edge",
        KB_RETRIEVAL_HMAC_KEY_CONTENTS: "${{graph.KB_RETRIEVAL_HMAC_KEY_CONTENTS}}",
      },
    },
    {
      name: "worker", image: images.worker, healthcheck: "/livez",
      variables: {
        ...application,
        PORT: "8081", KB_WORKER_HEALTH_LISTEN: "[::]:8081",
        KB_WORKER_ID: `${installationID}-worker`,
      },
    },
    {
      name: "graph", image: images.graph, healthcheck: "/livez", volumeMount: "/data",
      variables: {
        ...common,
        ...storageRole("KB_BACKUP", "backups"),
        PORT: "8091", KB_GRAPH_URI: "bolt://127.0.0.1:7687",
        KB_SUPERVISOR_ROOT: "/data/kb", KB_SUPERVISOR_CONTROL_LISTEN: "[::]:8091",
        KB_INSTALLATION_ID: installationID,
        KB_EVIDENCE_NAMESPACE: `${installationID}-evidence`,
        KB_BACKUP_NAMESPACE: `${installationID}-backups`,
        KB_BACKUP_MAX_BYTES: "4294967296",
        KB_GRAPH_SECRET_CONTENTS: graphSecret,
        KB_MAINTENANCE_SECRET_CONTENTS: maintenanceSecret,
        KB_RETRIEVAL_HMAC_KEY_CONTENTS: retrievalSecret,
        KB_JOURNAL_KEYRING_CONTENTS: `{"journal-1":"${journalKey}"}`,
        KB_BACKUP_KEYRING_CONTENTS: "${{shared.KB_BACKUP_KEYRING_CONTENTS}}",
        RAILWAY_RUN_UID: "0",
        KB_INITIALIZE_GRAPH_VOLUME: "1",
      },
    },
  ];
  return { buckets: ["evidence", "journal", "backups"], services };
}

if (import.meta.main) {
  const [api, worker, graph, ...rest] = process.argv.slice(2);
  if (!api || !worker || !graph || rest.length !== 0) {
    console.error("Usage: bun run deploy/railway/provision.ts API_IMAGE WORKER_IMAGE GRAPH_IMAGE");
    process.exitCode = 2;
  } else {
    console.log(JSON.stringify(templateTopology({ api, worker, graph }), null, 2));
  }
}
