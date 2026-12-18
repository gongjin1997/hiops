# Added to the generated sample shell scripts, after the original checks.
# The service checks have no artifact directory. Never install during verification.
if [ -z "$HIOPS_ARTIFACT_DIR" ] || [ "$HIOPS_ACTION" = check ]; then exit 0; fi
umask 077
case "$HIOPS_HOST" in sample-node-[1234]) ;; *) exit 80 ;; esac
case "$HIOPS_SERVICE" in
  cfg-core|auth-svc|order-api) file="$HIOPS_SERVICE.conf" ;;
  report-worker) file=report-worker.bin ;;
  *) exit 81 ;;
esac
case "$HIOPS_ARTIFACT_DIR" in
  */artifact-stage/sample-erp/"$HIOPS_VERSION"/"$HIOPS_SERVICE") ;;
  *) exit 82 ;;
esac
state="$HIOPS_ARTIFACT_DIR/../../../qa38"
test -f "$state/fixture"
test -s "$HIOPS_ARTIFACT_DIR/$file"
start=$(awk '{ print $22 }' /proc/$$/stat)
rate=$(printenv ORDER_RATE_LIMIT || true)
printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$HIOPS_HOST" "$HIOPS_SERVICE" "$HIOPS_VERSION" "$HIOPS_ACTION" "$$" "$start" "$rate" >> "$state/attempts.tsv"
if { [ -e "$state/stop" ] || [ -e "$state/disconnect" ]; } && [ "$HIOPS_SERVICE" = cfg-core ]; then
  exec sleep 120
fi
if [ -e "$state/retry" ] && [ "$HIOPS_SERVICE" = report-worker ]; then
  echo 'QA38_REPORT_WORKER_FAILURE' >&2
  exit 37
fi
dest="$state/active/$HIOPS_HOST/$HIOPS_SERVICE"
mkdir -p "$dest"
cp "$HIOPS_ARTIFACT_DIR/$file" "$dest/$file.tmp"
mv "$dest/$file.tmp" "$dest/$file"
printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$HIOPS_HOST" "$HIOPS_SERVICE" "$HIOPS_VERSION" "$HIOPS_ACTION" "$$" "$start" "$rate" > "$dest/applied.tmp"
mv "$dest/applied.tmp" "$dest/applied.tsv"
