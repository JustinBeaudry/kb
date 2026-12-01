#!/bin/sh
set -eu
if [ "$(id -u)" = 0 ]; then
  [ "${KB_INITIALIZE_GRAPH_VOLUME:-}" = 1 ] || { echo graph_root_start_requires_volume_init >&2; exit 1; }
  /usr/local/bin/kb-graph-volume-init
  exec /usr/bin/setpriv --reuid=7474 --regid=7474 --clear-groups --no-new-privs \
    /usr/local/bin/kb-runtime-entrypoint /usr/local/bin/kb-supervisor "$@"
fi
exec /usr/local/bin/kb-runtime-entrypoint /usr/local/bin/kb-supervisor "$@"
