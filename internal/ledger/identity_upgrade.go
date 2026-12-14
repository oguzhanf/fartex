package ledger

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The migration lock and the case locks cover both the reconstruction and
// publication. A failed count check rolls back the schema version as well.
func upgradeIdentities(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM cases c WHERE EXISTS
		(SELECT FROM entities WHERE case_id=c.id AND kind='host') ORDER BY id FOR UPDATE`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := upgradeCaseIdentities(ctx, tx, id); err != nil {
			return fmt.Errorf("upgrade host identities in case %s: %w", id, err)
		}
	}
	return nil
}

func upgradeCaseIdentities(ctx context.Context, tx pgx.Tx, caseID string) error {
	// A display is the first spelling seen. Even one retained occurrence
	// cannot establish that the spelling belongs to that particular event.
	if _, err := tx.Exec(ctx, `UPDATE entities SET
		attrs=CASE WHEN jsonb_typeof(attrs)='object' THEN attrs ELSE jsonb_build_object('legacy_attrs',attrs) END
			|| jsonb_build_object('legacy_ambiguous',true,'legacy_display',display),
		display=display || ' (legacy ambiguous)' WHERE case_id=$1 AND kind='host'`, caseID); err != nil {
		return err
	}
	// Generation keys identify original rows, independent of the order of
	// processing or the UUIDs assigned to recovered entities.
	if _, err := tx.Exec(ctx, `WITH originals AS MATERIALIZED (
		SELECT f.id,f.host_entity_id,f.occurrence_count FROM findings f JOIN entities e ON e.id=f.host_entity_id
		WHERE f.case_id=$1 AND e.case_id=$1 AND e.kind='host'
	), retained AS MATERIALIZED (
		SELECT f.id,f.host_entity_id,o.id AS occurrence,o.evidence_id,
			coalesce(o.lake_locator,o.channel||':'||o.record_id) AS locator
		FROM originals f JOIN finding_occurrences o ON o.finding_id=f.id AND o.case_id=$1
	)
	INSERT INTO identity_lineage(case_id,generation,legacy_id,finding_id,occurrence_id,evidence_id,locator,occurrence_count)
	SELECT $1::uuid,'v2:occurrence:'||occurrence,host_entity_id,id,occurrence,evidence_id,locator,1 FROM retained
	UNION ALL
	SELECT $1::uuid,'v2:balance:'||f.id,f.host_entity_id,f.id,NULL,NULL,NULL,f.occurrence_count-count(r.occurrence)
	FROM originals f LEFT JOIN retained r ON r.id=f.id GROUP BY f.id,f.host_entity_id,f.occurrence_count
	HAVING f.occurrence_count>count(r.occurrence)`, caseID); err != nil {
		return err
	}
	claims, err := recoverHostClaims(ctx, tx, caseID)
	if err != nil {
		return err
	}
	var reconciled bool
	if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (
		SELECT FROM findings f JOIN entities e ON e.id=f.host_entity_id
		LEFT JOIN identity_lineage l ON l.finding_id=f.id AND l.case_id=f.case_id
		WHERE f.case_id=$1 AND e.kind='host' GROUP BY f.id
		HAVING f.occurrence_count<>coalesce(sum(l.occurrence_count),0)
	)`, caseID).Scan(&reconciled); err != nil {
		return err
	}
	if !reconciled {
		return fmt.Errorf("legacy host occurrence counts disagree")
	}
	// Give recovered nodes the original finding's source restrictions. No
	// aggregate edge or assertion is copied to a new endpoint.
	if _, err := tx.Exec(ctx, `INSERT INTO finding_entities(finding_id,entity_id,role)
		SELECT DISTINCT finding_id,entity_id,'record_host' FROM identity_lineage
		WHERE case_id=$1 AND entity_id IS NOT NULL`, caseID); err != nil {
		return err
	}
	rev, err := appendGraphRevision(ctx, tx, caseID, "migration", now(), GraphMutation{})
	if err != nil || len(claims) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO identity_claims(case_id,revision,actor_id,body)
		SELECT $1,$2,'migration',claim FROM jsonb_array_elements($3::jsonb) claim`, caseID, rev, claims)
	return err
}

func recoverHostClaims(ctx context.Context, tx pgx.Tx, caseID string) ([]IdentityClaim, error) {
	// The usual legacy sample omitted Computer. Never substitute WorkstationName,
	// the sender, a display name, or an event from a different locator.
	rows, err := tx.Query(ctx, `SELECT l.generation,e.key,l.evidence_id::text,l.occurrence_id::text,l.locator,
		coalesce(o.fields->>'Computer',o.fields->>'source_computer')
		FROM identity_lineage l JOIN entities e ON e.id=l.legacy_id
		JOIN finding_occurrences o ON o.id=l.occurrence_id JOIN findings f ON f.id=l.finding_id
		JOIN evidence s ON s.id=l.evidence_id AND s.case_id=l.case_id
		WHERE l.case_id=$1 AND f.evidence_id=l.evidence_id AND o.channel<>'' AND o.record_id>=0
		AND jsonb_typeof(coalesce(o.fields->'Computer',o.fields->'source_computer'))='string'
		AND (NOT o.fields ?& ARRAY['Computer','source_computer'] OR o.fields->'Computer'=o.fields->'source_computer')
		AND graph_reference(l.case_id,jsonb_build_object('Kind','occurrence','ObjectID',o.id::text,
			'EvidenceID',l.evidence_id::text,'Locator',l.locator))
		ORDER BY l.occurrence_id`, caseID)
	if err != nil {
		return nil, err
	}
	type source struct{ generation, key, evidence, occurrence, locator, computer string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var s source
		err := row.Scan(&s.generation, &s.key, &s.evidence, &s.occurrence, &s.locator, &s.computer)
		return s, err
	})
	if err != nil {
		return nil, err
	}
	var claims []IdentityClaim
	entities := make(map[string]string)
	for _, s := range sources {
		name := strings.ToLower(strings.TrimSuffix(s.computer, "."))
		label, _, _ := strings.Cut(name, ".")
		scope := IdentityScope{ObservationScope: s.evidence, Vantage: s.evidence}
		host, ok := HostWithScope(name, scope)
		if !ok || host.Attrs["form"] != "fqdn" || !validDNSName(name) || label != s.key {
			continue
		}
		id := entities[host.Key]
		if id == "" {
			id = NewID()
			if _, err := tx.Exec(ctx, `INSERT INTO entities(id,case_id,kind,key,display,attrs)
				VALUES ($1,$2,'host',$3,$4,$5)`, id, caseID, host.Key, host.Display, host.Attrs); err != nil {
				return nil, err
			}
			entities[host.Key] = id
		}
		if _, err := tx.Exec(ctx, `UPDATE identity_lineage SET entity_id=$3 WHERE case_id=$1 AND generation=$2`,
			caseID, s.generation, id); err != nil {
			return nil, err
		}
		claims = append(claims, IdentityClaim{EntityID: "entity:" + id, Kind: "fqdn", Value: name, Scope: scope,
			Evidence: SupportRef{Kind: "occurrence", ObjectID: s.occurrence, EvidenceID: s.evidence, Locator: s.locator}})
	}
	return claims, nil
}
