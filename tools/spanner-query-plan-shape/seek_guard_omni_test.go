//go:build integration && omni

package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanalyzer/plancontract"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIntegrationSeekGuardAndRangeOnOmni(t *testing.T) {
	ddl := `CREATE TABLE TestGroups (G STRING(MAX) NOT NULL, Kind STRING(MAX) NOT NULL, Token STRING(MAX), Flag STRING(MAX)) PRIMARY KEY(G);
 CREATE TABLE Entries (G STRING(MAX) NOT NULL, Kind STRING(MAX) NOT NULL, Item STRING(MAX) NOT NULL, Seq INT64 NOT NULL) PRIMARY KEY(G,Kind,Item,Seq);
 CREATE TABLE Ranges (Id INT64 NOT NULL, Lo INT64 NOT NULL, Hi INT64 NOT NULL) PRIMARY KEY(Id);
 CREATE INDEX RangeBounds ON Ranges(Lo,Hi);
 CREATE TABLE Notes (Bucket INT64 NOT NULL, Id INT64 NOT NULL, Txt STRING(MAX)) PRIMARY KEY(Bucket,Id);
 CREATE INDEX ByText ON Notes(Txt);
 CREATE NULL_FILTERED INDEX ByPresentText ON Notes(Txt);
 CREATE TABLE ScanSamples (Region INT64 NOT NULL, Slot INT64 NOT NULL, Id INT64 NOT NULL) PRIMARY KEY(Region,Slot,Id);
 CREATE TABLE Dictionary (Code STRING(MAX) NOT NULL, Label STRING(MAX)) PRIMARY KEY(Code);
 CREATE TABLE Products (Zone INT64 NOT NULL, Id INT64 NOT NULL, Code STRING(MAX) NOT NULL, Rank INT64 NOT NULL) PRIMARY KEY(Zone,Id);
 CREATE INDEX ByZoneCode ON Products(Zone,Code);
 CREATE TABLE LookupKeys (Name STRING(MAX) NOT NULL, Digest BYTES(32) NOT NULL) PRIMARY KEY(Name);
 CREATE TABLE KeyHistory (Digest BYTES(32) NOT NULL, Name STRING(MAX) NOT NULL, Seq INT64 NOT NULL, Value INT64) PRIMARY KEY(Digest,Name,Seq);
 CREATE TABLE NullableKeys (K STRING(MAX), V INT64 NOT NULL) PRIMARY KEY(K);`
	ddls, err := parseBuiltInDDLs("seek-guard.sql", ddl)
	if err != nil {
		t.Fatal(err)
	}
	clients := openOmniClients(t, ddls)
	t.Run("bounded-exclusion-profile", func(t *testing.T) { checkBoundedExclusionProfile(t, clients.Client) })
	t.Run("forced-null-filtered-index-with-null-predicate", func(t *testing.T) {
		query := queryCase{SQL: "SELECT Id FROM Notes@{FORCE_INDEX=ByPresentText,SEEKABLE_KEY_SIZE=0} WHERE Txt IS NULL"}
		for _, version := range []int{1, 5, 9} {
			_, err := analyzeVersionedSearchGraphPlan(t, clients.Client, query, version)
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "filters nulls") {
				t.Errorf("optimizer version %d: expected a rejected null-filtered index, got %v", version, err)
			}
		}
	})
	correlated := func(filter string) string {
		return "SELECT grp.G,ARRAY(SELECT e.Seq FROM Entries e WHERE " + filter + ") AS entries FROM TestGroups grp WHERE grp.G=@g"
	}
	for _, c := range []struct {
		name, sql, scan, width string
		seek, residual         []string
		params                 map[string]interface{}
	}{
		{"apply-batch", "SELECT d.Label,p.Rank FROM Dictionary d JOIN@{JOIN_METHOD=APPLY_JOIN,FORCE_JOIN_ORDER=TRUE} Products p ON p.Code=d.Code WHERE p.Zone=@z AND d.Code!='0000' ORDER BY p.Rank,d.Code", "Products", "2", []string{"Zone"}, []string{"Code"}, map[string]interface{}{"z": int64(1)}},
		{"computed-prefix", "SELECT h.Value FROM LookupKeys k JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyHistory h ON h.Digest=SHA256(k.Name) AND h.Name=k.Name", "KeyHistory", "2", []string{"Digest", "Name"}, nil, nil},
		{"stored-prefix", "SELECT h.Value FROM LookupKeys k JOIN@{JOIN_METHOD=APPLY_JOIN, FORCE_JOIN_ORDER=TRUE, BATCH_MODE=FALSE} KeyHistory h ON h.Digest=k.Digest AND h.Name=k.Name", "KeyHistory", "0", []string{"Digest", "Name"}, nil, nil},
		{"nullable-pk", "SELECT V FROM NullableKeys WHERE K=@k", "NullableKeys", "0", []string{"K"}, []string{"K"}, map[string]interface{}{"k": "x"}},
		{"nonnull-literal", "@{AUTO_PARAMETER='OFF'} SELECT Id FROM Notes@{FORCE_INDEX=ByText} WHERE Txt='x'", "ByText", "0", []string{"Txt"}, nil, nil},
		{"baseline", correlated("e.G=grp.G AND e.Kind=grp.Kind"), "Entries", "0", []string{"G", "Kind"}, nil, map[string]interface{}{"g": "x"}},
		{"outer-guard", correlated("e.G=grp.G AND grp.Kind='a'"), "Entries", "2", []string{"G"}, nil, map[string]interface{}{"g": "x"}},
		{"two-guards", correlated("e.G=grp.G AND e.Kind=grp.Kind AND grp.Token='a' AND grp.Flag='b'"), "Entries", "3", []string{"G", "Kind"}, nil, map[string]interface{}{"g": "x"}},
		{"range-and-guard", correlated("e.G=grp.G AND e.Kind=grp.Kind AND e.Item>grp.Token AND grp.Flag='b'"), "Entries", "3", []string{"G", "Item", "Kind"}, nil, map[string]interface{}{"g": "x"}},
		{"full-key", correlated("e.G=grp.G AND e.Kind=grp.Kind AND e.Item=grp.Token AND e.Seq=1 AND grp.Flag='b'"), "Entries", "4", []string{"G", "Item", "Kind", "Seq"}, nil, map[string]interface{}{"g": "x"}},
		{"null", "SELECT Id FROM Notes@{FORCE_INDEX=ByText} WHERE Txt IS NULL", "ByText", "1", []string{"Txt"}, nil, nil},
		{"null-zero", "SELECT Id FROM Notes@{FORCE_INDEX=ByText,SEEKABLE_KEY_SIZE=0} WHERE Txt IS NULL", "ByText", "0", nil, []string{"Txt"}, nil},
		{"exclusion", "SELECT Id FROM Notes WHERE Bucket=@b AND Id<=@hi AND Id!=@skip", "Notes", "2", []string{"Bucket", "Id"}, nil, map[string]interface{}{"b": int64(1), "hi": int64(9), "skip": int64(4)}},
		{"unbounded-exclusion", "SELECT Id FROM Notes WHERE Bucket=@b AND Id!=@skip", "Notes", "0", []string{"Bucket"}, []string{"Id"}, map[string]interface{}{"b": int64(1), "skip": int64(4)}},
		{"between", "SELECT Id FROM Ranges@{FORCE_INDEX=RangeBounds} WHERE @v BETWEEN Lo AND Hi", "RangeBounds", "0", nil, []string{"Hi", "Lo"}, map[string]interface{}{"v": int64(3)}},
		{"expanded", "SELECT Id FROM Ranges@{FORCE_INDEX=RangeBounds} WHERE Lo<=@v AND @v<=Hi", "RangeBounds", "1", []string{"Lo"}, []string{"Hi"}, map[string]interface{}{"v": int64(3)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan, err := analyzeVersionedSearchGraphPlan(t, clients.Client, queryCase{SQL: c.sql, Params: c.params}, 9)
			if err != nil {
				t.Fatal(err)
			}
			keys := map[string][]string{
				"ByText": {"Txt"}, "NullableKeys": {"K"}, "KeyHistory": {"Digest", "Name", "Seq"},
				"RangeBounds": {"Lo", "Hi"}, "Entries": {"G", "Kind", "Item", "Seq"},
				"Products": {"Zone", "Id"}, "Notes": {"Bucket", "Id"},
			}
			targets := []plancontract.ScanTarget{{Name: c.scan, KeyColumns: keys[c.scan]}}
			for _, p := range plancontract.NormalizeAccessPaths(plan, targets) {
				if p.ScanTarget != c.scan {
					continue
				}
				switch c.name {
				case "null":
					if p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != 0 || len(p.SeekKeyPredicates) != 1 || p.SeekKeyPredicates[0].Kind != plancontract.SeekKeyPredicateNullPoint {
						t.Fatalf("IS NULL classification: %+v", p.SeekKeyPredicates)
					}
				case "computed-prefix", "stored-prefix":
					if p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != 2 {
						t.Fatalf("digest lookup classification: %+v", p.SeekKeyPredicates)
					}
				case "apply-batch", "outer-guard", "two-guards", "range-and-guard", "full-key":
					// Outer-only guards have an upstream producer and do not
					// constrain keys. Kinds are literals so that this file
					// does not need a newer plancontract than the pinned one.
					want := map[string]int64{"apply-batch": 1, "outer-guard": 1, "two-guards": 2, "range-and-guard": 2, "full-key": 4}[c.name]
					guards := 0
					for _, k := range p.SeekKeyPredicates {
						if k.Kind == "outer_guard" {
							guards++
						}
					}
					if p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != want || guards == 0 {
						t.Fatalf("outer guard classification: %+v", p.SeekKeyPredicates)
					}
				case "exclusion":
					last := p.SeekKeyPredicates[len(p.SeekKeyPredicates)-1]
					if last.Kind != "exclusion" || last.Column != "Id" || p.LeadingEqualityPrefix == nil || *p.LeadingEqualityPrefix != 1 {
						t.Fatalf("exclusion classification: %+v", p.SeekKeyPredicates)
					}
				}
				if c.name == "apply-batch" && (len(p.SeekConditions) != 1 || !strings.Contains(p.SeekConditions[0].Expression, "$batched_")) {
					t.Fatalf("missing batch input guard: %v", p.SeekConditions)
				}
				if p.SeekableKeySize != c.width || !slices.Equal(c.seek, p.SeekColumns) || !slices.Equal(c.residual, p.ResidualColumns) {
					t.Fatalf("width %q seek %v residual %v conditions %v %v", p.SeekableKeySize, p.SeekColumns, p.ResidualColumns, p.SeekConditions, p.ResidualConditions)
				}
				return
			}
			t.Fatalf("missing scan %s", c.scan)
		})
	}
}

func checkBoundedExclusionProfile(t *testing.T, client *spanner.Client) {
	t.Helper()
	ctx := t.Context()
	_, err := client.ReadWriteTransaction(ctx, func(ctx context.Context, tx *spanner.ReadWriteTransaction) error {
		_, err := tx.Update(ctx, spanner.Statement{SQL: "INSERT INTO ScanSamples (Region,Slot,Id) SELECT 1,IF(n<64,2,n),n FROM UNNEST(GENERATE_ARRAY(0,65)) n"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		suffix, scanned, seeks string
		rows                   int64
	}{{"", "66", "1", 66}, {" AND Slot!=2", "2", "2", 2}} {
		ro := client.Single()
		iter := ro.QueryWithStats(ctx, spanner.Statement{SQL: "@{OPTIMIZER_VERSION=9} SELECT COUNT(*) FROM ScanSamples WHERE Region=1 AND Slot<=65" + c.suffix})
		var count int64
		err := iter.Do(func(row *spanner.Row) error { return row.Columns(&count) })
		ro.Close()
		if err != nil || count != c.rows {
			t.Fatalf("count=%d err=%v", count, err)
		}
		var found bool
		for _, node := range iter.QueryPlan.GetPlanNodes() {
			if node.GetMetadata().GetFields()["scan_target"].GetStringValue() != "ScanSamples" {
				continue
			}
			stats := node.GetExecutionStats().GetFields()
			stat := func(k string) string { return stats[k].GetStructValue().GetFields()["total"].GetStringValue() }
			if stat("scanned_rows") != c.scanned || stat("Seek Count") != c.seeks {
				t.Fatalf("unexpected scan work for %q: %v", c.suffix, stats)
			}
			found = true
		}
		if !found {
			t.Fatal("missing ScanSamples PROFILE scan")
		}
	}
}
