#!/bin/sh
# Local demonstration only. Start the packaged Open HAND service for five minutes.
set -eu
umask 077
: "${HIOPS_ARTIFACT_DIR:?}" "${HIOPS_PORT:?}" "${JAVA_HOME:?}"
java="$JAVA_HOME/bin/java"
test -x "$java" && "$java" -version 2>&1 | grep -q 'version "1\.8\.' || {
    echo 'Set JAVA_HOME to a Java 8 installation on this node.' >&2
    exit 1
}
case "$HIOPS_PORT" in ''|*[!0-9]*) exit 1;; esac
test "$HIOPS_PORT" -gt 1023 && test "$HIOPS_PORT" -lt 65536
for util in curl timeout; do command -v "$util" >/dev/null; done
run=$(mktemp -d /tmp/hiops-c7n.XXXXXXXX)
if ! cp "$HIOPS_ARTIFACT_DIR/app.jar" "$run/app.jar"; then
    rm -f "$run/app.jar"; rmdir "$run"; exit 1
fi
url="http://127.0.0.1:$HIOPS_PORT"
(
    trap 'rm -f "$run/app.jar" "$run/service.log"; rmdir "$run"' EXIT
    cd "$run"
    timeout -k 10s 300s "$java" -Xms64m -Xmx384m -XX:ActiveProcessorCount=2 \
        -Djava.net.preferIPv4Stack=true -jar "$run/app.jar" \
        --server.address=127.0.0.1 --server.port="$HIOPS_PORT" --management.port=-1 \
        --eureka.instance.hostname=localhost --eureka.client.serviceUrl.defaultZone="$url/eureka/" \
        --eureka.client.register-with-eureka=false --eureka.client.fetch-registry=false
) </dev/null >"$run/service.log" 2>&1 &
pid=$!
count=0
while [ "$count" -lt 150 ]; do
    kill -0 "$pid" 2>/dev/null || break
    if grep -q 'Started EurekaServerApplication' "$run/service.log" &&
       [ "$(curl --noproxy 127.0.0.1 -fsS --max-time 2 "$url/service-instances/hiops" 2>/dev/null)" = '[]' ]; then
        echo "Open HAND registry responds on loopback port $HIOPS_PORT. Demo ends five minutes after launch."
        exit 0
    fi
    count=$((count+1))
    sleep 0.5
done
echo "Check Java 8 and local port $HIOPS_PORT. The registry did not respond in time." >&2
exit 1
