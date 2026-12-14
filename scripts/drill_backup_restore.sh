#!/usr/bin/env bash
# B4 数据恢复演练：pg_dump 逻辑备份 → 恢复到独立库 → 标记行 + 逐表计数核对 → 记录 RTO。
# 只读源库（仅写 drill_ledger 标记表），只删除 drill_ 前缀的目标库。
set -euo pipefail

CT=${CT:-x04-pg}
PGUSER=${PGUSER:-postgres}
SRC_DB=${SRC_DB:-orders}
DST_DB=${DST_DB:-drill_restore_$(date +%Y%m%d%H%M%S)}

die() { echo "drill: $*" >&2; exit 2; }

case "$DST_DB" in drill_*) ;; *) die "拒绝：DST_DB 必须以 drill_ 开头（当前 '$DST_DB'）";; esac
[ "$DST_DB" != "$SRC_DB" ] || die "拒绝：目标库不能等于源库"
podman inspect -f '{{.State.Running}}' "$CT" 2>/dev/null | grep -q true || die "容器 $CT 未运行"

now_ms() { python3 -c 'import time;print(int(time.time()*1000))'; }
q() { podman exec "$CT" psql -U "$PGUSER" -d "$1" -tAc "$2"; }

marker="drill-$(date +%s)-$$"
podman exec "$CT" psql -U "$PGUSER" -d "$SRC_DB" -q \
  -c "create table if not exists drill_ledger(id text primary key, created_at timestamptz default now());" \
  -c "insert into drill_ledger(id) values ('$marker');"

dumpfile=$(mktemp -t ggo-drill-XXXXXX.dump)
trap 'rm -f "$dumpfile"' EXIT

t0=$(now_ms)
podman exec "$CT" pg_dump -U "$PGUSER" -Fc -d "$SRC_DB" > "$dumpfile"
t1=$(now_ms)

podman exec "$CT" psql -U "$PGUSER" -d postgres -q -c "create database \"$DST_DB\""
podman exec -i "$CT" pg_restore -U "$PGUSER" -d "$DST_DB" --no-owner --exit-on-error < "$dumpfile"
t2=$(now_ms)

got=$(q "$DST_DB" "select count(*) from drill_ledger where id='$marker'")
if [ "$got" != "1" ]; then
  echo "RPO FAIL: 标记行 $marker 未恢复"
  podman exec "$CT" psql -U "$PGUSER" -d postgres -q -c "drop database \"$DST_DB\"" || true
  exit 1
fi

mismatch=0
tables=0
while read -r t; do
  [ -n "$t" ] || continue
  tables=$((tables+1))
  a=$(q "$SRC_DB" "select count(*) from \"$t\"")
  b=$(q "$DST_DB" "select count(*) from \"$t\"")
  if [ "$a" != "$b" ]; then
    echo "COUNT MISMATCH $t src=$a dst=$b"
    mismatch=$((mismatch+1))
  fi
done < <(q "$SRC_DB" "select table_name from information_schema.tables where table_schema='public' and table_type='BASE TABLE' order by 1")

podman exec "$CT" psql -U "$PGUSER" -d postgres -q -c "drop database \"$DST_DB\""

cat <<EOF
drill_backup_restore
  container: $CT
  source_db: $SRC_DB
  target_db: $DST_DB (dropped after verify)
  marker: $marker
  tables_checked: $tables
  count_mismatch: $mismatch
  dump_ms: $((t1-t0))
  restore_verify_ms: $((t2-t1))
  rto_ms: $((t2-t0))
  rpo_marker_present: 1
EOF

[ "$mismatch" = 0 ] || exit 1
