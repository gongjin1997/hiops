package legacyappmodel

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/lib/pq"
)

// RestoreCSBOrderOwners protects receipts accepted by the shipped read-only
// workflow, including finished and paused orders. The old receipt has a hash
// of its original environment, source app, supplier app, method and endpoint.
// Match that complete fingerprint even if only another environment still has
// a registration for the same site. No provider request or credential is used.
func RestoreCSBOrderOwners(ctx context.Context, tx *sql.Tx, environment, namespace string, sites map[string]*CSBOrderReader) error {
	if len(sites) == 0 {
		return nil
	}
	table := pq.QuoteIdentifier(namespace) + ".liveops_deployment_doc"
	query := `SELECT o.id,o.payload->>'appId',t.id,t.payload->>'csbOrderReceipt',o.payload->>'esImportSourceApp',o.payload->>'csbScope'
 FROM ` + table + ` o JOIN ` + table + ` t ON t.family=$2 AND t.id=o.payload->>'csbTaskId'
 WHERE o.family=$1 AND o.id>$3 AND o.payload->>'executor'=$4 AND o.payload->>'esImportState'=$5
 AND coalesce(o.payload->>'csbActor','')<>'' AND coalesce(o.payload->>'appId','')<>'' AND coalesce(o.payload->>'csbScope','')<>''
 AND coalesce(o.payload->>'esImportSourceApp','')<>'' AND t.payload->>'appId'=o.payload->>'appId'
 AND t.payload->>'opsId'=o.id AND t.payload->>'taskType'='createEC2' AND t.payload->>'esImportState'=$6
 AND t.payload->>'esImportSourceApp'=o.payload->>'esImportSourceApp'
 AND t.payload->>'csbOrderReceipt'=o.payload->>'providerJobId' ORDER BY o.id LIMIT 256`
	type scopeFingerprint struct{ source, fingerprint string }
	matched := map[scopeFingerprint]*CSBOrderReader{}
	conflict := resourceNetworkID("csb-order-conflicting-historical-owners-v1")
	last := ""
	for {
		rows, err := tx.QueryContext(ctx, query, resourceOrderFamily, resourceTaskFamily, last, csbResourceExecutor, esImportCSBApproved, esImportPending)
		if err != nil {
			return err
		}
		group := map[string]string{}
		count := 0
		for rows.Next() {
			var id, app, step, number, source, fingerprint string
			if err = rows.Scan(&id, &app, &step, &number, &source, &fingerprint); err != nil {
				rows.Close()
				return err
			}
			last = id
			count++
			if !validHistoricalEC2ID(number) || !validHistoricalEC2ID(step) || !validHistoricalEC2ID(id) {
				continue
			}
			origin := scopeFingerprint{source, fingerprint}
			reader, seen := matched[origin]
			if !seen {
				reader = matchHistoricalCSBSite(environment, source, fingerprint, sites)
				matched[origin] = reader
			}
			if reader == nil {
				continue
			}
			key := csbResourceKey(reader, "order", number)
			owner := (service{parameterEnvironment: environment}).csbOwner(app, id, step)
			if prior := group[key]; prior != "" && prior != owner {
				owner = conflict
			}
			group[key] = owner
		}
		err = rows.Err()
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if len(group) > 0 {
			keys, owners := make([]string, 0, len(group)), make([]string, 0, len(group))
			for key, owner := range group {
				keys = append(keys, key)
				owners = append(owners, owner)
			}
			// Different original orders with the same physical number remain
			// visible locally. Neither may dispatch work using that number.
			_, err = tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner AS present(resource_key,owner_key)
SELECT k,owner FROM unnest($1::text[],$2::text[]) AS receipt(k,owner) ORDER BY k
ON CONFLICT(resource_key) DO UPDATE SET owner_key=$3
WHERE present.owner_key<>EXCLUDED.owner_key AND present.owner_key<>$3`, pq.Array(keys), pq.Array(owners), conflict)
			if err != nil {
				return err
			}
		}
		if count < 256 {
			return nil
		}
	}
}

func matchHistoricalCSBSite(environment, source, fingerprint string, sites map[string]*CSBOrderReader) *CSBOrderReader {
	for _, r := range sites {
		if r == nil {
			continue
		}
		for _, endpoint := range []string{r.connection.Endpoint, r.site} {
			for _, method := range []string{http.MethodPost, http.MethodGet} {
				if csbReadScope(environment, source, r.connection.ProviderApp, method, endpoint) == fingerprint {
					return r
				}
			}
		}
	}
	return nil
}
