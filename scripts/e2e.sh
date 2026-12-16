#!/usr/bin/env bash
# End-to-end integration check for v2sub against mock Gately API.
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
W="$(mktemp -d "${TMPDIR:-/tmp}/v2sub-e2e.XXXXXX")"; trap 'rm -rf "$W"' EXIT
MOCK="$ROOT/scripts/mock_gately.py"
TOKEN=gtl_test_token_123
SUBTOKEN=sub_secret_456
PASS=0; FAIL=0
ok(){ PASS=$((PASS+1)); echo "PASS: $1"; }
bad(){ FAIL=$((FAIL+1)); echo "FAIL: $1"; }
chk(){ if eval "$2"; then ok "$1"; else bad "$1"; fi; }

pkill -f "$MOCK" 2>/dev/null; pkill -f "$ROOT/bin/v2sub" 2>/dev/null
rm -rf "$W"; mkdir -p "$W"; cd "$W"
cp "$ROOT/template.json" .
cp "$ROOT/scripts/e2e-config.yaml" config.yaml
cat > rules.json <<'EOF'
{"mode":"ok","rules":[
 {"key":"s-nas","name":"nas","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:45678"}},
 {"key":"s-web","name":"web","enable":true,"state":{"status":"ok","publicAddr":"203.0.113.10:55678"}},
 {"key":"s-down","name":"down","enable":true,"state":{"status":"pending","publicAddr":""}},
 {"key":"s-off","name":"off","enable":false,"state":{"status":"ok","publicAddr":"203.0.113.10:60001"}}
]}
EOF

python3 "$MOCK" rules.json 18181 "$TOKEN" 2>mock.log &
MOCKPID=$!
sleep 0.4
export GATELY_TOKEN=$TOKEN SUB_TOKEN=$SUBTOKEN
"$ROOT/bin/v2sub" -config config.yaml > service.log 2>&1 &
SVCPID=$!
for i in $(seq 1 40); do curl -sf http://127.0.0.1:18080/healthz >/dev/null 2>&1 && break; sleep 0.25; done

B=http://127.0.0.1:18080
AUTH="Authorization: Bearer $SUBTOKEN"

# --- basic subscription behaviour
code=$(curl -s -o $W/nas.b64 -w '%{http_code}' -H "$AUTH" "$B/sub/nas")
chk "GET /sub/nas 200" '[ "$code" = 200 ]'
chk "request to upstream carries Authorization: Bearer (mock 401 not hit)" '! grep -q "401" mock.log'
nas=$(base64 -d $W/nas.b64 | head -c 200)
chk "nas link vmess with port 45678" 'echo "$nas" | grep -q "^vmess://" && echo "${nas#vmess://}" | base64 -d | grep -q "\"port\":\"45678\""'
code=$(curl -s -o $W/all.b64 -w '%{http_code}' -H "$AUTH" "$B/sub/all")
chk "GET /sub/all 200" '[ "$code" = 200 ]'
all=$(base64 -d $W/all.b64)
chk "/sub/all contains nas+web links (2 lines)" '[ "$(echo "$all" | grep -c "://")" = 2 ] && echo "$all" | grep -q "^vmess://" && echo "$all" | grep -q "^vless://"'
chk "web link has port 55678" 'echo "$all" | grep "^vless://" | grep -q ":55678"'
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$AUTH" "$B/sub/nope"); chk "unknown name 404" '[ "$code" = 404 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$AUTH" "$B/sub/bad%20name"); chk "illegal name 400" '[ "$code" = 400 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$AUTH" "$B/sub/down"); chk "unavailable (status pending) 503" '[ "$code" = 503 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$AUTH" "$B/sub/all"); chk "/sub/all 200 with token" '[ "$code" = 200 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' "$B/sub/nas"); chk "missing token 401" '[ "$code" = 401 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer wrong" "$B/sub/nas"); chk "wrong token 401" '[ "$code" = 401 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' "$B/sub/nas?token=$SUBTOKEN"); chk "query token 200" '[ "$code" = 200 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$B/api/v1/refresh?token=$SUBTOKEN"); chk "POST refresh query token rejected 401" '[ "$code" = 401 ]'
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "$AUTH" "$B/api/v1/refresh"); chk "POST refresh header token 200" '[ "$code" = 200 ]'

# --- generated v2ray config
python3 - <<'PY'
import json
c=json.load(open("out/combined.json"))
ports=[ib["port"] for ib in c["inbounds"]]
assert sorted(ports)==[45678,55678], ports
assert any(ib["tag"]=="nas" for ib in c["inbounds"])
s=open("out/combined.json").read()
assert "{PORT}" not in s and "{NAME}" not in s
print("combined.json valid, ports", ports)
PY
chk "out/combined.json valid JSON, {PORT} replaced, ports 45678/55678" '[ $? = 0 ]'
chk "combined.json.bak absent on first write (nothing pre-existing)" '! test -f out/combined.json.bak'

# --- JSON format and metadata
code=$(curl -s -o $W/nas.json -w '%{http_code}' -H "$AUTH" "$B/sub/nas?format=json"); chk "?format=json 200" '[ "$code" = 200 ]'
chk "json subscription has port 45678" 'python3 -c "import json;d=json.load(open(\"$W/nas.json\"));assert d[\"port\"]==45678" 2>/dev/null'
etag=$(curl -s -D - -o /dev/null -H "$AUTH" "$B/sub/nas" | tr -d '\r' | awk -F': ' 'tolower($1)=="etag"{print $2}')
code=$(curl -s -o /dev/null -w '%{http_code}' -H "$AUTH" -H "If-None-Match: $etag" "$B/sub/nas"); chk "ETag If-None-Match -> 304" '[ "$code" = 304 ]'
subs=$(curl -s -H "$AUTH" "$B/api/v1/subscriptions")
chk "metadata: nas v1, down unavailable with reason, no links leaked" 'python3 -c "
import json,sys
d=json.loads(sys.argv[1])
m={x[\"name\"]:x for x in d}
assert m[\"nas\"][\"port\"]==45678 and m[\"nas\"][\"version\"]==1
assert m[\"down\"][\"available\"]==False and m[\"down\"][\"error_kind\"] in (\"unavailable\",\"not_found\",\"invalid_value\")
assert \"link\" not in m[\"nas\"] and \"vmess://\" not in json.dumps(d)
" "$subs"'

# --- Web UI
code=$(curl -s -o $W/index.html -w '%{http_code}' "$B/"); chk "GET / serves Web UI 200" '[ "$code" = 200 ] && grep -qi "<html" $W/index.html'
for f in style.css app.js; do code=$(curl -s -o /dev/null -w '%{http_code}' "$B/$f"); chk "GET /$f 200" '[ "$code" = 200 ]'; done

# --- dynamic port change: upstream changes nas 45678->45679, refresh_interval 2s
python3 - <<'PY'
import json
st=json.load(open("rules.json"))
st["rules"][0]["state"]["publicAddr"]="203.0.113.10:45679"
st["rules"][2]["enable"]=True; st["rules"][2]["state"]={"status":"ok","publicAddr":"203.0.113.10:45680"}
json.dump(st,open("rules.json","w"))
PY
sleep 3
nas=$(curl -s -H "$AUTH" "$B/sub/nas" | base64 -d)
chk "auto refresh: nas moved to port 45679" 'echo "${nas#vmess://}" | base64 -d | grep -q "\"port\":\"45679\""'
chk "auto refresh: combined.json updated to 45679" 'grep -q "45679" out/combined.json && ! grep -q "45678" out/combined.json'
chk "backup combined.json.bak keeps old port 45678" 'test -f out/combined.json.bak && grep -q 45678 out/combined.json.bak'
subs=$(curl -s -H "$AUTH" "$B/api/v1/subscriptions")
chk "versions: nas=2 web=1 down now available v1, stale false" 'python3 -c "
import json,sys
m={x[\"name\"]:x for x in json.loads(sys.argv[1])}
assert m[\"nas\"][\"version\"]==2, m[\"nas\"]
assert m[\"web\"][\"version\"]==1, m[\"web\"]
assert m[\"down\"][\"available\"]==True and m[\"down\"][\"version\"]==2 and m[\"down\"][\"port\"]==45680, m[\"down\"]  # placeholder -> link counts as content change
assert m[\"nas\"][\"stale\"]==False
" "$subs"'

# --- upstream 401: bad Gately token (rewrite env requires restart) -> test via restart with wrong token
# --- upstream 500: stale + keep snapshot + auth_error for 401
pkill -f "$MOCK"; sleep 0.3
python3 "$MOCK" rules.json 18181 "$TOKEN" 2>>mock.log &
sleep 0.4
printf '{"mode":"500","rules":%s}' "$(python3 -c "import json;print(json.dumps(json.load(open('rules.json'))['rules']))")" > rules.json
sleep 3.5
h=$(curl -s "$B/healthz"); prov=$(curl -s -H "$AUTH" "$B/api/v1/providers")
chk "upstream 500 -> stale=true, last_error set, healthz degraded" 'python3 -c "
import json,sys
p=json.loads(sys.argv[1])[0]; h=json.loads(sys.argv[2])
assert p[\"stale\"]==True and p[\"last_status_code\"]==500 and p[\"last_error\"], p
assert h[\"status\"]==\"degraded\", h
" "$prov" "$h"'
code=$(curl -s -o $W/nas-stale.b64 -w '%{http_code}' -H "$AUTH" "$B/sub/nas")
chk "during upstream failure old snapshot still served (45679, 200)" '[ "$code" = 200 ] && echo "$(base64 -d $W/nas-stale.b64 | sed "s#^vmess://##")" | base64 -d | grep -q 45679'
subs=$(curl -s -H "$AUTH" "$B/api/v1/subscriptions")
chk "during failure: versions unchanged (nas=2, web=1), stale=true" 'python3 -c "
import json,sys
m={x[\"name\"]:x for x in json.loads(sys.argv[1])}
assert m[\"nas\"][\"version\"]==2 and m[\"web\"][\"version\"]==1 and m[\"nas\"][\"stale\"]==True, m
" "$subs"'

# --- bad json
printf '{"mode":"badjson","rules":[]}' > rules.json
curl -s -o /dev/null -X POST -H "$AUTH" "$B/api/v1/refresh"
prov=$(curl -s -H "$AUTH" "$B/api/v1/providers")
chk "upstream bad JSON -> stale + error, no crash" 'python3 -c "
import json,sys
p=json.loads(sys.argv[1])[0]; assert p[\"stale\"]==True and \"JSON\" in p[\"last_error\"].upper(), p
" "$prov"'

# --- upstream 403 auth error message
printf '{"mode":"403","rules":[]}' > rules.json
curl -s -o /dev/null -X POST -H "$AUTH" "$B/api/v1/refresh"
prov=$(curl -s -H "$AUTH" "$B/api/v1/providers")
chk "upstream 403 -> auth_error=true, explicit auth message" 'python3 -c "
import json,sys
p=json.loads(sys.argv[1])[0]; assert p[\"auth_error\"]==True and \"鉴权\" in p[\"last_error\"], p
" "$prov"'

# --- restart while upstream is down: restore snapshot from state.json
pkill -f "$MOCK"; pkill -f "$ROOT/bin/v2sub"; sleep 0.5
"$ROOT/bin/v2sub" -config config.yaml > service2.log 2>&1 &
SVCPID=$!
for i in $(seq 1 60); do curl -sf http://127.0.0.1:18080/healthz >/dev/null 2>&1 && break; sleep 0.25; done
code=$(curl -s -o $W/nas-restart.b64 -w '%{http_code}' -H "$AUTH" "$B/sub/nas")
chk "restart with upstream down: serves restored snapshot 200 port 45679" '[ "$code" = 200 ] && base64 -d $W/nas-restart.b64 | grep -q . && echo "$(base64 -d $W/nas-restart.b64 | sed "s#^vmess://##")" | base64 -d | grep -q 45679'
subs=$(curl -s -H "$AUTH" "$B/api/v1/subscriptions")
chk "after restart: nas version preserved 2, stale=true" 'python3 -c "
import json,sys
m={x[\"name\"]:x for x in json.loads(sys.argv[1])}
assert m[\"nas\"][\"version\"]==2 and m[\"nas\"][\"stale\"]==True, m[\"nas\"]
" "$subs"'

pkill -f "$ROOT/bin/v2sub"; pkill -f "$MOCK"
echo "SUMMARY: PASS=$PASS FAIL=$FAIL"
[ "$FAIL" = 0 ]
