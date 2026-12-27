#!/bin/bash
# cutover.sh PROJECT...: moves the tickets of the projects from Plane into the store of the installed daemon.
# A person runs it in a terminal. It never deletes a folder.
# A test sets CUTOVER_CONFIG to the home of a test daemon, with its own CUTOVER_STOP and CUTOVER_START.
set -euo pipefail
umask 077

die() { echo "cutover: $*" >&2; exit 1; }
step() { printf '\n== %s (%s)\n' "$1" "$(date +%H:%M:%S)"; }

[ $# -gt 0 ] || die "usage: cutover.sh PROJECT..."
names=()
for a in "$@"; do names+=("$(echo "$a" | tr '[:lower:]' '[:upper:]')"); done
# join SEP: the names of the projects in one word.
join() { local IFS=$1; echo "${names[*]}"; }
list=$(join ,)

pulls=${CUTOVER_PULLS:-/Volumes/NVMac/oversire/plane-pull}
tool=${CUTOVER_TOOL:-/Volumes/NVMac/oversire/plane-dry-run/bin/plane-move}
keep=${CUTOVER_KEEP:-/Volumes/NVMac/oversire}
config=${CUTOVER_CONFIG:-$HOME/.config/oversire/daemon}
tokens=${CUTOVER_TOKEN_FILE:-$HOME/.cli-tools/plane-cli/config.toml}
stop=${CUTOVER_STOP:-oversire daemon uninstall}
start=${CUTOVER_START:-oversire daemon install}
# The load writes nothing in these folders of the data folder, so the copy does not have them.
left_out="visor verify app-backups spool logs"

data=$(plutil -extract dataDir raw -o - "$config/config.json" 2>/dev/null) || data=$HOME/.local/share/oversire
if [ -n "${CUTOVER_CONFIG:-}" ]; then
  [ -n "${CUTOVER_STOP:-}" ] && [ -n "${CUTOVER_START:-}" ] || die "a test sets CUTOVER_STOP and CUTOVER_START"
  [ "$data" != "$HOME/.local/share/oversire" ] || die "a test sets dataDir in its config.json"
  export OVERSIRE_DAEMON_HOME=$config
else
  [ -z "${OVERSIRE_DAEMON_HOME:-}" ] || die "OVERSIRE_DAEMON_HOME is set. Open a new terminal."
fi

# pull CALLS: reads the changes, with at most CALLS in one minute. A full pull --changed of the open items comes before
# this script: they need some thousand calls, and the daemon is off in the last pull.
pull() {
  for p in "${names[@]}"; do
    PLANE_API_TOKEN=$token "$tool" pull --changed --skip-open --per-minute "$1" --project "$p" --dir "$pulls" --events "$data/core.db"
  done
}

step "Checks before the move"
[ -t 0 ] && [ -t 1 ] || die "run it in a terminal"
[ -x "$tool" ] || die "there is no tool at $tool"
token=$(python3 -I -c 'import sys, tomllib; print(tomllib.load(open(sys.argv[1], "rb"))["api_key"])' "$tokens") ||
  die "there is no Plane token in $tokens"
backup=$(oversire backup folder) || die "the daemon does not answer"
[ -d "$backup" ] || die "there is no backup folder. Set one: oversire backup folder PATH"

need=$(du -sk "$config" | cut -f1)
for e in "$data"/*; do
  case " $left_out " in *" ${e##*/} "*) continue ;; esac
  case ${e##*/} in failed-*) continue ;; esac
  need=$((need + $(du -sk "$e" | cut -f1)))
done
free=$(df -Pk "$keep" | awk 'NR==2 {print $4}')
[ "$free" -gt $((need + need / 2 + 1048576)) ] || die "$keep has $((free / 1024)) MB free. The copy needs $((need / 1024)) MB"

files=0
for p in "${names[@]}"; do
  marker=$pulls/$p/pull.json
  [ -f "$marker" ] || die "there is no pull of $p in $pulls"
  # A --changed run that stopped has "since". The pull below ends it.
  [ "$(plutil -extract complete raw -o - "$marker")" = true ] || plutil -extract since raw -o - "$marker" >/dev/null 2>&1 ||
    die "the first pull of $p is not complete"
  [ ! -d "$pulls/$p/files" ] || files=$((files + $(du -sk "$pulls/$p/files" | cut -f1)))
done
free=$(df -Pk "$data" | awk 'NR==2 {print $4}')
[ "$free" -gt $((files + 2097152)) ] || die "the disk of $data has $((free / 1024)) MB free. That is not enough"
echo "Projects $list. Copy: $((need / 1024)) MB in $keep."

step "What can still write to these projects"
"$tool" check --project "$list" --dir "$pulls" --data "$config" ||
  die "the load stops for this. Nothing changed"
# These commands only show. Some exit with a code when they have nothing to show.
for p in "${names[@]}"; do
  oversire autopilot --project "$p" || true
  oversire queue ls --project "$p" || true
done
oversire runbook runs --open || true
oversire conduct status || true
sessions=$(oversire session ls)
echo "Sessions of these projects on this machine:"
echo "$sessions" | grep -E "[[:space:]]($(join '|'))-[0-9]+([[:space:]]|$)" || echo "  none"
echo
echo "Pause the autopilot, the queue lanes and the runs of these projects, and end their sessions."
printf 'The daemon stops in this run. Go on? Type yes: '
read -r answer
[ "$answer" = yes ] || die "stopped. Nothing changed"

saved=
stage=on
finish() {
  status=$?
  case $stage in
  on) [ $status -eq 0 ] || printf '\nThe move stopped. The daemon runs and the store did not change.\n' ;;
  off) printf '\nThe move stopped. The daemon is off and the store did not change. Start it:\n  %s\n' "$start" ;;
  saved)
    not=
    for e in $left_out 'failed-*'; do not="$not ! -name '$e'"; done
    aside=$data/failed-$stamp
    printf '\nThe move stopped. The daemon is off and the store can have a part of the move.\n'
    printf 'Do not start the daemon before these commands. They put back the copy and delete nothing:\n\n'
    printf "  mkdir '%s'\n" "$aside"
    printf "  (cd '%s' && find . -mindepth 1 -maxdepth 1%s -exec /bin/mv {} '%s/' \\;)\n" "$data" "$not" "$aside"
    printf "  rsync -a '%s/data/' '%s/'\n" "$saved" "$data"
    printf "  rsync -a '%s/config/' '%s/'\n" "$saved" "$config"
    printf '  %s\n' "$start"
    ;;
  started) [ $status -eq 0 ] || printf '\nThe daemon started after the load. The copy of before is at %s\n' "$saved" ;;
  esac
}
trap finish EXIT
trap 'exit 130' INT TERM HUP

step "Pull the changes, with the daemon on"
pull 30
oversire backup now
oversire backup check

step "Stop the daemon"
stopped_at=$SECONDS
stage=off
eval "$stop"
for i in $(seq 60); do
  lsof "$data/core.db" >/dev/null 2>&1 || break
  [ "$i" -lt 60 ] || die "a program still has $data/core.db open"
  sleep 1
done

step "Pull the last changes"
pull 55

step "Copy the config folder and the data folder"
stamp=$(date +%Y%m%d-%H%M%S)
saved=$keep/before-$(join -)-$stamp
mkdir -m 700 "$saved" "$saved/config" "$saved/data"
excludes=('--exclude=/failed-*')
for e in $left_out; do excludes+=("--exclude=/$e"); done
rsync -a "$config/" "$saved/config/"
rsync -a "${excludes[@]}" "$data/" "$saved/data/"
echo "Check the databases of the copy."
find "$saved" -name '*.db' | while IFS= read -r db; do
  result=$(sqlite3 "$db" 'PRAGMA integrity_check' | head -1)
  [ "$result" = ok ] || die "the copy $db is damaged: $result"
done
echo "The copy is in $saved"

step "Load"
stage=saved
"$tool" load --real --project "$list" --dir "$pulls" --data "$config" 2>&1 | tee "$saved/load.txt"

step "Compare"
"$tool" compare --project "$list" --dir "$pulls" --data "$config" 2>&1 | tee "$saved/compare.txt"
"$tool" refs --data "$config"

step "Start the daemon"
stage=started
eval "$start"
for i in $(seq 120); do
  oversire project ls >/dev/null 2>&1 && break
  [ "$i" -lt 120 ] || die "the daemon does not answer. See ~/Library/Logs/oversire-daemon.log"
  sleep 1
done
echo "The daemon answers. It was off for $((SECONDS - stopped_at)) seconds."

step "Compare through the daemon"
"$tool" compare --project "$list" --dir "$pulls" --data "$config" 2>&1 | tee "$saved/compare-daemon.txt"

step "Check by eye"
cat <<EOF
For each project of $list:
  oversire project ls
  oversire item list --project P --limit 10
  oversire item show KEY          (three tickets that have files. Open one file in the browser.)
  oversire epic list --project P  (open one epic)
  oversire intake list --project P
  one ticket with a relation to another project, and one queue lane: oversire queue show P
Then start the autopilot and the queue lanes again.
The copy of before is at $saved. Keep it until the watch ends.
EOF
