#!/bin/bash
# Atrium: servers are cut into units given to owners; a deploy goes into the
# owner's free units (one copy per server); revoking a unit stops what ran in it.
set -euo pipefail
echo ">>> cut each server into 2 units for alice"
fyp unit split server-1 -count 2 -owner alice
fyp unit split server-2 -count 2 -owner alice
echo; echo ">>> alice deploys billing with 2 copies"
fyp deploy billing -image docker.io/traefik/whoami -port 80 -replicas 2 -owner alice
sleep 15
fyp units; echo; fyp ls
echo; echo ">>> a visitor calls billing twice (two copies answer)"
for _ in 1 2; do curl -s -H 'x-piko-endpoint: billing' http://localhost:8000/ | head -1; done
echo; echo ">>> bob deploys with no units of his own: it waits"
fyp deploy report -image docker.io/traefik/whoami -port 80 -owner bob
sleep 5; fyp ls | grep -E 'NAME|report'
UNIT=$(fyp units | awk '$NF=="billing" {print $1; exit}')
echo; echo ">>> admin revokes $UNIT (it runs a copy of billing)"
fyp unit revoke "$UNIT"
sleep 12
fyp units; echo; fyp ls
echo; echo ">>> admin gives the freed unit to bob: his app starts in it"
fyp unit assign "$UNIT" -owner bob
sleep 12
fyp units
