// Package dynamo is the DynamoDB adapter of store.Store. It uses one table with these keys:
//
//	pk  = C#<company>                       one partition per company (all its data, tenant isolation)
//	sk  = F#D#<driver>                      driver
//	      F#V#T#<plate> / F#V#R#<plate>     tractor / trailer
//	      F#FU#<id>                         administrative fleet unit
//	      F#FI#<plate>                      unique fleet-unit plate reservation
//	      F#O#<number, 10 digits>           service order
//	      F#P#<driver>                      last position
//	      T#<driver>                        trip
//	      S#order                           order number sequence
//	      V#<driver>#<time>#<random>        speed violation
//	pk  = TEL#<company>#<driver>            telemetry, one partition per driver
//	sk  = <time>                            (expires with the ttl attribute)
//
// Local secondary index lsi1 (pk, lsi1sk) holds the orders of each driver: lsi1sk = D#<driver>#<number>.
// It is a local index so that it can be read with strong consistency, which the rules need.
//
// Every item has `v` (version, for optimistic concurrency) and `d` (the item as JSON). Keeping the
// body as JSON lets the entities grow without table changes. Items of the same company share one
// partition, so a company is limited to 10 GB (the limit of a table with a local index); telemetry
// is kept apart so it cannot eat that room.
package dynamo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/urea2027-maker/urea-back/internal/api"
	"github.com/urea2027-maker/urea-back/internal/model"
	"github.com/urea2027-maker/urea-back/internal/store"
)

const (
	attrPK  = "pk"
	attrSK  = "sk"
	attrLSI = "lsi1sk"
	attrV   = "v"
	attrD   = "d"
	attrAt  = "at"
	attrTTL = "ttl"

	// IndexOrdersByDriver is the name of the local secondary index.
	IndexOrdersByDriver = "lsi1"

	// TelemetryRetention is how long GPS samples are kept. The table must have TTL enabled on `ttl`.
	TelemetryRetention = 7 * 24 * time.Hour

	timeFormat = "2006-01-02T15:04:05.000000000Z" // fixed width, so text order is time order
)

// API is the part of the DynamoDB client this adapter uses.
type API interface {
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, opts ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	BatchWriteItem(ctx context.Context, in *dynamodb.BatchWriteItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.BatchWriteItemOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, opts ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

type Store struct {
	db    API
	table string
	now   func() time.Time
}

var _ store.Store = (*Store)(nil)

func New(db API, table string) *Store {
	return &Store{db: db, table: table, now: time.Now}
}

type attrs = map[string]types.AttributeValue

func s(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func n(v int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(v, 10)}
}

func pkOf(company string) string { return "C#" + company }

func (st *Store) checkCompany(company string) error {
	if !store.ValidCompany(company) {
		return fmt.Errorf("%w: company id", store.ErrInvalid)
	}
	return nil
}

func orderNum(number int) string { return fmt.Sprintf("%010d", number) }

func skDriver(id string) string            { return "F#D#" + id }
func skUser(id string) string              { return "F#U#" + id }
func skFleetUnit(id string) string         { return "F#FU#" + id }
func skFleetUnitPlate(plate string) string { return "F#FI#" + plate }
func skTrip(id string) string              { return "T#" + id }
func skPos(id string) string               { return "F#P#" + id }
func skOrder(num int) string               { return "F#O#" + orderNum(num) }
func skVehicle(v model.Vehicle) string {
	if v.Kind == model.Tractor {
		return "F#V#T#" + v.Plate
	}
	return "F#V#R#" + v.Plate
}

const skSeq = "S#order"

func body(item any) string {
	b, err := json.Marshal(item)
	if err != nil {
		panic(err) // plain data types; cannot fail
	}
	return string(b)
}

func unmarshal[T any](m attrs) (v T, version int64, err error) {
	d, ok := m[attrD].(*types.AttributeValueMemberS)
	if !ok {
		return v, 0, errors.New("dynamo: item without body")
	}
	if err := json.Unmarshal([]byte(d.Value), &v); err != nil {
		return v, 0, fmt.Errorf("dynamo: decoding item: %w", err)
	}
	if vv, ok := m[attrV].(*types.AttributeValueMemberN); ok {
		version, _ = strconv.ParseInt(vv.Value, 10, 64)
	}
	return v, version, nil
}

func (st *Store) getItem(ctx context.Context, company, sk string) (attrs, error) {
	out, err := st.db.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(st.table), ConsistentRead: aws.Bool(true),
		Key: attrs{attrPK: s(pkOf(company)), attrSK: s(sk)},
	})
	if err != nil {
		return nil, fmt.Errorf("dynamo: get: %w", err)
	}
	if len(out.Item) == 0 {
		return nil, store.ErrNotFound
	}
	return out.Item, nil
}

func get[T any](ctx context.Context, st *Store, company, sk string) (store.Versioned[T], error) {
	if err := st.checkCompany(company); err != nil {
		return store.Versioned[T]{}, err
	}
	m, err := st.getItem(ctx, company, sk)
	if err != nil {
		return store.Versioned[T]{}, err
	}
	item, version, err := unmarshal[T](m)
	return store.Versioned[T]{Item: item, Version: version}, err
}

// query reads every page of a query, always with strong consistency.
func (st *Store) query(ctx context.Context, in dynamodb.QueryInput, limit int) ([]attrs, error) {
	in.TableName, in.ConsistentRead = aws.String(st.table), aws.Bool(true)
	var out []attrs
	for {
		if limit > 0 {
			in.Limit = aws.Int32(int32(limit - len(out)))
		}
		res, err := st.db.Query(ctx, &in)
		if err != nil {
			return nil, fmt.Errorf("dynamo: query: %w", err)
		}
		out = append(out, res.Items...)
		if res.LastEvaluatedKey == nil || (limit > 0 && len(out) >= limit) {
			return out, nil
		}
		in.ExclusiveStartKey = res.LastEvaluatedKey
	}
}

func (st *Store) GetFleet(ctx context.Context, company string) (store.Fleet, error) {
	if err := st.checkCompany(company); err != nil {
		return store.Fleet{}, err
	}

	items, err := st.query(ctx, dynamodb.QueryInput{
		KeyConditionExpression:    aws.String("#pk = :pk AND begins_with(#sk, :p)"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#sk": attrSK},
		ExpressionAttributeValues: attrs{":pk": s(pkOf(company)), ":p": s("F#")},
	}, 0)
	if err != nil {
		return store.Fleet{}, err
	}
	f := store.Fleet{Positions: map[string]model.Position{}}
	for _, m := range items {
		sk := m[attrSK].(*types.AttributeValueMemberS).Value
		switch {
		case strings.HasPrefix(sk, "F#FU#"):
			unit, _, err := unmarshal[model.FleetUnit](m)
			if err != nil {
				return store.Fleet{}, err
			}
			f.Vehicles = append(f.Vehicles,
				model.Vehicle{Kind: model.Tractor, Plate: unit.TractorPlate},
				model.Vehicle{Kind: model.Trailer, Plate: unit.TrailerPlate},
			)
		case strings.HasPrefix(sk, "F#D#"):
			d, _, err := unmarshal[model.Driver](m)
			if err != nil {
				return store.Fleet{}, err
			}
			f.Drivers = append(f.Drivers, d)
		case strings.HasPrefix(sk, "F#U#"):
			u, _, err := unmarshal[model.UserProfile](m)
			if err != nil {
				return store.Fleet{}, err
			}
			f.Users = append(f.Users, u)
		case strings.HasPrefix(sk, "F#V#"):
			v, _, err := unmarshal[model.Vehicle](m)
			if err != nil {
				return store.Fleet{}, err
			}
			f.Vehicles = append(f.Vehicles, v)
		case strings.HasPrefix(sk, "F#O#"):
			o, _, err := unmarshal[api.ServiceOrder](m)
			if err != nil {
				return store.Fleet{}, err
			}
			f.Orders = append(f.Orders, o)
		case strings.HasPrefix(sk, "F#P#"):
			p, _, err := unmarshal[model.Position](m)
			if err != nil {
				return store.Fleet{}, err
			}
			f.Positions[strings.TrimPrefix(sk, "F#P#")] = p
		}
	}
	uniqueVehicles := make([]model.Vehicle, 0, len(f.Vehicles))
	seenVehicles := map[string]bool{}
	for _, vehicle := range f.Vehicles {
		key := string(vehicle.Kind) + "/" + vehicle.Plate
		if !seenVehicles[key] {
			uniqueVehicles = append(uniqueVehicles, vehicle)
			seenVehicles[key] = true
		}
	}
	f.Vehicles = uniqueVehicles
	sort.Slice(f.Vehicles, func(i, j int) bool {
		a, b := f.Vehicles[i], f.Vehicles[j]
		return a.Kind < b.Kind || a.Kind == b.Kind && a.Plate < b.Plate
	})
	sort.Slice(f.Users, func(i, j int) bool { return f.Users[i].ID < f.Users[j].ID })
	return f, nil // drivers and orders already come sorted by their keys
}

func (st *Store) ListFleetUnits(ctx context.Context, company string) ([]store.Versioned[model.FleetUnit], error) {
	if err := st.checkCompany(company); err != nil {
		return nil, err
	}
	items, err := st.query(ctx, dynamodb.QueryInput{
		KeyConditionExpression:    aws.String("#pk = :pk AND begins_with(#sk, :prefix)"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#sk": attrSK},
		ExpressionAttributeValues: attrs{":pk": s(pkOf(company)), ":prefix": s("F#FU#")},
	}, 0)
	if err != nil {
		return nil, err
	}
	units := make([]store.Versioned[model.FleetUnit], 0, len(items))
	for _, item := range items {
		unit, version, err := unmarshal[model.FleetUnit](item)
		if err != nil {
			return nil, err
		}
		units = append(units, store.Versioned[model.FleetUnit]{Item: unit, Version: version})
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Item.TractorPlate < units[j].Item.TractorPlate })
	return units, nil
}

func (st *Store) GetFleetUnit(ctx context.Context, company, id string) (store.Versioned[model.FleetUnit], error) {
	if !store.ValidID(id) {
		return store.Versioned[model.FleetUnit]{}, orInvalid(st.checkCompany(company))
	}
	return get[model.FleetUnit](ctx, st, company, skFleetUnit(id))
}

func (st *Store) GetDriver(ctx context.Context, company, id string) (store.Versioned[model.Driver], error) {
	if !store.ValidID(id) {
		return store.Versioned[model.Driver]{}, orInvalid(st.checkCompany(company))
	}
	return get[model.Driver](ctx, st, company, skDriver(id))
}

func (st *Store) ListUserProfiles(ctx context.Context, company string) ([]model.UserProfile, error) {
	if err := st.checkCompany(company); err != nil {
		return nil, err
	}
	items, err := st.query(ctx, dynamodb.QueryInput{
		KeyConditionExpression:    aws.String("#pk = :pk AND begins_with(#sk, :prefix)"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#sk": attrSK},
		ExpressionAttributeValues: attrs{":pk": s(pkOf(company)), ":prefix": s("F#U#")},
	}, 0)
	if err != nil {
		return nil, err
	}
	profiles := make([]model.UserProfile, 0, len(items))
	for _, item := range items {
		profile, _, err := unmarshal[model.UserProfile](item)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].ID < profiles[j].ID })
	return profiles, nil
}

func (st *Store) GetUser(ctx context.Context, company, id string) (store.Versioned[model.UserProfile], error) {
	if !store.ValidID(id) {
		return store.Versioned[model.UserProfile]{}, orInvalid(st.checkCompany(company))
	}
	return get[model.UserProfile](ctx, st, company, skUser(id))
}

func (st *Store) GetTrip(ctx context.Context, company, id string) (store.Versioned[model.Trip], error) {
	if !store.ValidID(id) {
		return store.Versioned[model.Trip]{}, orInvalid(st.checkCompany(company))
	}
	return get[model.Trip](ctx, st, company, skTrip(id))
}

func (st *Store) ListTrips(ctx context.Context, company string) ([]store.TripRecord, error) {
	if err := st.checkCompany(company); err != nil {
		return nil, err
	}
	items, err := st.query(ctx, dynamodb.QueryInput{
		KeyConditionExpression:    aws.String("#pk = :pk AND begins_with(#sk, :prefix)"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#sk": attrSK},
		ExpressionAttributeValues: attrs{":pk": s(pkOf(company)), ":prefix": s("T#")},
	}, 0)
	if err != nil {
		return nil, err
	}
	trips := make([]store.TripRecord, 0, len(items))
	for _, item := range items {
		trip, version, err := unmarshal[model.Trip](item)
		if err != nil {
			return nil, err
		}
		trips = append(trips, store.TripRecord{Item: trip, Version: version})
	}
	sort.Slice(trips, func(i, j int) bool { return trips[i].Item.DriverID < trips[j].Item.DriverID })
	return trips, nil
}

func (st *Store) GetOrder(ctx context.Context, company, id string) (store.Versioned[api.ServiceOrder], error) {
	num, ok := store.OrderNumber(id)
	if !ok {
		return store.Versioned[api.ServiceOrder]{}, orInvalid(st.checkCompany(company))
	}
	return get[api.ServiceOrder](ctx, st, company, skOrder(num))
}

// orInvalid reports a bad company if there is one; otherwise the id was bad, which reads as not found.
func orInvalid(err error) error {
	if err != nil {
		return err
	}
	return store.ErrNotFound
}

func (st *Store) ListOrdersByDriver(ctx context.Context, company, id string) ([]api.ServiceOrder, error) {
	if err := st.checkCompany(company); err != nil {
		return nil, err
	}
	out := []api.ServiceOrder{}
	if !store.ValidID(id) {
		return out, nil
	}
	items, err := st.query(ctx, dynamodb.QueryInput{
		IndexName:                 aws.String(IndexOrdersByDriver),
		KeyConditionExpression:    aws.String("#pk = :pk AND begins_with(#l, :p)"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#l": attrLSI},
		ExpressionAttributeValues: attrs{":pk": s(pkOf(company)), ":p": s("D#" + id + "#")},
	}, 0)
	if err != nil {
		return nil, err
	}
	for _, m := range items {
		o, _, err := unmarshal[api.ServiceOrder](m)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

func (st *Store) GetPosition(ctx context.Context, company, id string) (model.Position, error) {
	if !store.ValidID(id) {
		return model.Position{}, orInvalid(st.checkCompany(company))
	}
	v, err := get[model.Position](ctx, st, company, skPos(id))
	return v.Item, err
}

func (st *Store) GetOrderSeq(ctx context.Context, company string) (store.Versioned[int], error) {
	v, err := get[int](ctx, st, company, skSeq)
	if errors.Is(err, store.ErrNotFound) {
		return store.Versioned[int]{}, nil
	}
	return v, err
}

// write describes one item of a Commit before it is turned into a DynamoDB operation.
type write struct {
	sk         string
	lsi        string // sort key of the local index, only for orders
	body       string
	expect     int64
	expectBody string
	remove     bool
}

func (st *Store) Commit(ctx context.Context, company string, w store.Writes) error {
	if err := w.Validate(); err != nil {
		return err
	}
	if err := st.checkCompany(company); err != nil {
		return err
	}
	var ws []write
	for _, p := range w.Vehicles {
		ws = append(ws, write{sk: skVehicle(p.Item), body: body(p.Item), expect: p.Version})
	}
	for _, m := range w.FleetUnits {
		if m.Delete {
			ws = append(ws, write{sk: skFleetUnit(m.Item.ID), expect: m.Version, remove: true})
			ws = append(ws,
				write{sk: skFleetUnitPlate(m.Item.TractorPlate), expectBody: body(m.Item.ID), remove: true},
				write{sk: skFleetUnitPlate(m.Item.TrailerPlate), expectBody: body(m.Item.ID), remove: true},
			)
			continue
		}
		ws = append(ws, write{sk: skFleetUnit(m.Item.ID), body: body(m.Item), expect: m.Version})
		previousPlates := map[string]bool{}
		if m.Previous != nil {
			previousPlates[m.Previous.TractorPlate] = true
			previousPlates[m.Previous.TrailerPlate] = true
		}
		nextPlates := map[string]bool{m.Item.TractorPlate: true, m.Item.TrailerPlate: true}
		for plate := range previousPlates {
			if !nextPlates[plate] {
				ws = append(ws, write{sk: skFleetUnitPlate(plate), expectBody: body(m.Item.ID), remove: true})
			}
		}
		for plate := range nextPlates {
			if !previousPlates[plate] {
				ws = append(ws, write{sk: skFleetUnitPlate(plate), body: body(m.Item.ID)})
			}
		}
	}
	for _, p := range w.Drivers {
		ws = append(ws, write{sk: skDriver(p.Item.ID), body: body(p.Item), expect: p.Version})
	}
	for _, p := range w.Users {
		ws = append(ws, write{sk: skUser(p.Item.ID), body: body(p.Item), expect: p.Version})
	}
	for _, p := range w.Trips {
		ws = append(ws, write{sk: skTrip(p.Item.DriverID), body: body(p.Item), expect: p.Version})
	}
	for _, p := range w.Orders {
		num, _ := store.OrderNumber(p.Item.Id)
		ws = append(ws, write{
			sk: skOrder(num), lsi: "D#" + p.Item.DriverId + "#" + orderNum(num), body: body(p.Item), expect: p.Version,
		})
	}
	if p := w.OrderSeq; p != nil {
		ws = append(ws, write{sk: skSeq, body: body(p.Item), expect: p.Version})
	}
	for _, d := range w.Deletes {
		sk := skUser(d.ID)
		if d.Kind == store.DeleteDriver {
			sk = skDriver(d.ID)
		}
		ws = append(ws, write{sk: sk, expect: d.Version, remove: true})
	}

	items := make([]types.TransactWriteItem, 0, len(ws))
	for _, x := range ws {
		items = append(items, st.op(company, x))
	}
	_, err := st.db.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
	return mapTransactError(err)
}

func (st *Store) op(company string, x write) types.TransactWriteItem {
	key := attrs{attrPK: s(pkOf(company)), attrSK: s(x.sk)}
	if x.remove {
		if x.expectBody != "" {
			return types.TransactWriteItem{Delete: &types.Delete{
				TableName: aws.String(st.table), Key: key,
				ConditionExpression:       aws.String("#d = :owner"),
				ExpressionAttributeNames:  map[string]string{"#d": attrD},
				ExpressionAttributeValues: attrs{":owner": s(x.expectBody)},
			}}
		}
		return types.TransactWriteItem{Delete: &types.Delete{
			TableName: aws.String(st.table), Key: key,
			ConditionExpression:       aws.String("#v = :expected"),
			ExpressionAttributeNames:  map[string]string{"#v": attrV},
			ExpressionAttributeValues: attrs{":expected": n(x.expect)},
		}}
	}
	names := map[string]string{"#pk": attrPK, "#v": attrV, "#d": attrD}
	if x.expect == store.AnyVersion {
		set := "SET #d = :d, #v = if_not_exists(#v, :zero) + :one"
		vals := attrs{":d": s(x.body), ":zero": n(0), ":one": n(1)}
		if x.lsi != "" {
			names["#l"] = attrLSI
			set += ", #l = :l"
			vals[":l"] = s(x.lsi)
		}
		delete(names, "#pk")
		return types.TransactWriteItem{Update: &types.Update{
			TableName: aws.String(st.table), Key: key, UpdateExpression: aws.String(set),
			ExpressionAttributeNames: names, ExpressionAttributeValues: vals,
		}}
	}
	item := attrs{attrPK: s(pkOf(company)), attrSK: s(x.sk), attrV: n(x.expect + 1), attrD: s(x.body)}
	if x.lsi != "" {
		item[attrLSI] = s(x.lsi)
	}
	put := &types.Put{TableName: aws.String(st.table), Item: item}
	if x.expect == 0 {
		put.ConditionExpression = aws.String("attribute_not_exists(#pk)")
		put.ExpressionAttributeNames = map[string]string{"#pk": attrPK}
	} else {
		put.ConditionExpression = aws.String("#v = :expected")
		put.ExpressionAttributeNames = map[string]string{"#v": attrV}
		put.ExpressionAttributeValues = attrs{":expected": n(x.expect)}
	}
	return types.TransactWriteItem{Put: put}
}

// mapTransactError turns "a condition failed" and "another transaction is touching the item" into
// ErrConflict, which the caller retries. Anything else is a real failure.
func mapTransactError(err error) error {
	if err == nil {
		return nil
	}
	var canceled *types.TransactionCanceledException
	if errors.As(err, &canceled) {
		for _, r := range canceled.CancellationReasons {
			if c := aws.ToString(r.Code); c == "ConditionalCheckFailed" || c == "TransactionConflict" {
				return store.ErrConflict
			}
		}
	}
	var conflict *types.TransactionConflictException
	if errors.As(err, &conflict) {
		return store.ErrConflict
	}
	return fmt.Errorf("dynamo: commit: %w", err)
}

func (st *Store) SetPosition(ctx context.Context, company, id string, p model.Position) error {
	if err := st.checkCompany(company); err != nil {
		return err
	}
	if !store.ValidID(id) {
		return fmt.Errorf("%w: driver id", store.ErrInvalid)
	}
	_, err := st.db.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(st.table),
		Item: attrs{
			attrPK: s(pkOf(company)), attrSK: s(skPos(id)), attrV: n(1), attrD: s(body(p)),
			attrAt: s(p.At.UTC().Format(timeFormat)),
		},
		// Only a newer (or the same) sample replaces the stored one: a late batch cannot move the marker back.
		ConditionExpression:       aws.String("attribute_not_exists(#pk) OR #at <= :at"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#at": attrAt},
		ExpressionAttributeValues: attrs{":at": s(p.At.UTC().Format(timeFormat))},
	})
	var failed *types.ConditionalCheckFailedException
	if errors.As(err, &failed) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dynamo: set position: %w", err)
	}
	return nil
}

func randomSuffix() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (st *Store) AppendViolation(ctx context.Context, company, id string, v api.SpeedViolation) error {
	if err := st.checkCompany(company); err != nil {
		return err
	}
	if !store.ValidID(id) {
		return fmt.Errorf("%w: driver id", store.ErrInvalid)
	}
	sk := "V#" + id + "#" + v.At.UTC().Format(timeFormat) + "#" + randomSuffix()
	_, err := st.db.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(st.table),
		Item:      attrs{attrPK: s(pkOf(company)), attrSK: s(sk), attrV: n(1), attrD: s(body(v))},
	})
	if err != nil {
		return fmt.Errorf("dynamo: append violation: %w", err)
	}
	return nil
}

func telPK(company, id string) string { return "TEL#" + company + "#" + id }

func (st *Store) AppendTelemetry(ctx context.Context, company, id string, samples []api.TelemetrySample) error {
	if err := st.checkCompany(company); err != nil {
		return err
	}
	if !store.ValidID(id) {
		return fmt.Errorf("%w: driver id", store.ErrInvalid)
	}
	// The same timestamp twice would be one item, and a batch may not name an item twice.
	byKey := map[string]types.WriteRequest{}
	for _, sm := range samples {
		sk := sm.At.UTC().Format(timeFormat)
		expires := sm.At.Add(TelemetryRetention).Unix()
		byKey[sk] = types.WriteRequest{PutRequest: &types.PutRequest{Item: attrs{
			attrPK: s(telPK(company, id)), attrSK: s(sk), attrD: s(body(sm)), attrTTL: n(expires),
		}}}
	}
	reqs := make([]types.WriteRequest, 0, len(byKey))
	for _, r := range byKey {
		reqs = append(reqs, r)
	}
	for len(reqs) > 0 {
		chunk := reqs
		if len(chunk) > 25 {
			chunk = chunk[:25]
		}
		reqs = reqs[len(chunk):]
		if err := st.batchWrite(ctx, chunk); err != nil {
			return err
		}
	}
	return nil
}

func (st *Store) batchWrite(ctx context.Context, reqs []types.WriteRequest) error {
	pending := map[string][]types.WriteRequest{st.table: reqs}
	for attempt := range 6 {
		out, err := st.db.BatchWriteItem(ctx, &dynamodb.BatchWriteItemInput{RequestItems: pending})
		if err != nil {
			return fmt.Errorf("dynamo: batch write: %w", err)
		}
		if len(out.UnprocessedItems) == 0 {
			return nil
		}
		pending = out.UnprocessedItems
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(20<<attempt) * time.Millisecond):
		}
	}
	return errors.New("dynamo: batch write: items still unprocessed after retries")
}

func (st *Store) ListViolations(ctx context.Context, company, id string, limit int) ([]api.SpeedViolation, error) {
	if err := st.checkCompany(company); err != nil {
		return nil, err
	}
	items, err := st.query(ctx, dynamodb.QueryInput{
		KeyConditionExpression:    aws.String("#pk = :pk AND begins_with(#sk, :p)"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK, "#sk": attrSK},
		ExpressionAttributeValues: attrs{":pk": s(pkOf(company)), ":p": s("V#" + id + "#")},
		ScanIndexForward:          aws.Bool(false),
	}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]api.SpeedViolation, 0, len(items))
	for _, m := range items {
		v, _, err := unmarshal[api.SpeedViolation](m)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (st *Store) ListTelemetry(ctx context.Context, company, id string, limit int) ([]api.TelemetrySample, error) {
	if err := st.checkCompany(company); err != nil {
		return nil, err
	}
	items, err := st.query(ctx, dynamodb.QueryInput{
		KeyConditionExpression:    aws.String("#pk = :pk"),
		ExpressionAttributeNames:  map[string]string{"#pk": attrPK},
		ExpressionAttributeValues: attrs{":pk": s(telPK(company, id))},
		ScanIndexForward:          aws.Bool(false),
	}, limit)
	if err != nil {
		return nil, err
	}
	out := make([]api.TelemetrySample, 0, len(items))
	for _, m := range items {
		v, _, err := unmarshal[api.TelemetrySample](m)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
