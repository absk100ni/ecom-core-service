package shipping

import (
	"context"
	"math/rand"
	"strings"
	"sync"
	"time"

	"ecom-core-service/internal/models"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	trackingWakeInterval      = 1 * time.Minute
	assignmentSyncInterval    = 2 * time.Minute
	customerRefreshStaleAfter = 2 * time.Minute
	trackingBatchSize         = 25
	trackingConcurrency       = 3
)

func (h *Handler) StartTrackingPoller(ctx context.Context) {
	if h.cfg.ShipmozoPublicKey == "" || h.cfg.ShipmozoPrivateKey == "" {
		return
	}
	go func() {
		h.backfillTrackingURLs(ctx)
		h.syncPushedOrders(ctx)
		h.pollTrackingBatch(ctx)
		ticker := time.NewTicker(trackingWakeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.backfillTrackingURLs(ctx)
				h.syncPushedOrders(ctx)
				h.pollTrackingBatch(ctx)
			}
		}
	}()
	log.Info("TRACK_POLLER", "Started", "wake_minutes", int(trackingWakeInterval.Minutes()), "batch_size", trackingBatchSize, "concurrency", trackingConcurrency)
}

// backfillTrackingURLs upgrades shipments imported before public Shipmozo links
// were persisted. It also checks that the denormalized order AWB still agrees
// with the canonical shipment AWB before exposing the link.
func (h *Handler) backfillTrackingURLs(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	filter := bson.M{
		"provider": "shipmozo",
		"awb":      bson.M{"$type": "string", "$ne": ""},
		"$or":      []bson.M{{"tracking_url": ""}, {"tracking_url": bson.M{"$exists": false}}},
	}
	cursor, err := h.db.Collection("shipments").Find(ctx, filter, options.Find().SetLimit(trackingBatchSize))
	if err != nil {
		log.Warn("TRACK_URL_BACKFILL", "Failed to query shipments", "err", err)
		return
	}
	var shipments []models.Shipment
	if err := cursor.All(ctx, &shipments); err != nil {
		cursor.Close(ctx)
		return
	}
	cursor.Close(ctx)

	for _, shipment := range shipments {
		trackingURL := shipmozoPublicTrackingURL(h.cfg.ShipmozoPublicKey, shipment.AWB)
		if trackingURL == "" {
			continue
		}

		var order models.Order
		if err := h.db.Collection("orders").FindOne(ctx, bson.M{"_id": shipment.OrderID}).Decode(&order); err != nil {
			continue
		}
		if order.TrackingID != "" && strings.TrimSpace(order.TrackingID) != strings.TrimSpace(shipment.AWB) {
			_, _ = h.db.Collection("orders").UpdateOne(ctx, bson.M{"_id": order.ID}, bson.M{"$set": bson.M{
				"shipment_reconciliation_required": true,
				"shipment_reconciliation_error":    "Order AWB does not match the canonical shipment AWB",
				"updated_at":                       time.Now(),
			}})
			continue
		}

		now := time.Now()
		_, _ = h.db.Collection("shipments").UpdateOne(ctx, bson.M{"_id": shipment.ID, "$or": filter["$or"]}, bson.M{"$set": bson.M{"tracking_url": trackingURL, "updated_at": now}})
		_, _ = h.db.Collection("orders").UpdateOne(ctx, bson.M{"_id": order.ID}, bson.M{"$set": bson.M{"tracking_id": shipment.AWB, "tracking_url": trackingURL, "updated_at": now}})
	}
}

func (h *Handler) syncPushedOrders(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	now := time.Now()
	filter := bson.M{
		"shipmozo_order_id":                bson.M{"$type": "string", "$ne": ""},
		"shipment_id":                      bson.M{"$in": []interface{}{"", nil}},
		"status":                           "processing",
		"shipment_reconciliation_required": bson.M{"$ne": true},
		"$or":                              []bson.M{{"shipmozo_sync_at": bson.M{"$lte": now}}, {"shipmozo_sync_at": bson.M{"$exists": false}}},
	}
	cursor, err := h.db.Collection("orders").Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "shipmozo_sync_at", Value: 1}}).SetLimit(trackingBatchSize))
	if err != nil {
		log.Error("ORDER_SYNC", "Failed to query pushed Shipmozo orders", "err", err)
		return
	}
	var orders []models.Order
	if err := cursor.All(ctx, &orders); err != nil {
		cursor.Close(ctx)
		return
	}
	cursor.Close(ctx)
	sem := make(chan struct{}, trackingConcurrency)
	var wg sync.WaitGroup
	for _, order := range orders {
		order := order
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			h.syncPushedOrder(parent, &order)
		}()
	}
	wg.Wait()
}

func (h *Handler) syncPushedOrder(parent context.Context, order *models.Order) {
	now := time.Now()
	claim, err := h.db.Collection("orders").UpdateOne(parent, bson.M{
		"_id": order.ID, "shipment_id": bson.M{"$in": []interface{}{"", nil}},
		"$or": []bson.M{{"shipmozo_sync_lease_until": bson.M{"$lt": now}}, {"shipmozo_sync_lease_until": bson.M{"$exists": false}}},
	}, bson.M{"$set": bson.M{"shipmozo_sync_lease_until": now.Add(2 * time.Minute)}})
	if err != nil || claim.MatchedCount == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	detail, detailErr := h.provider.GetOrderDetail(ctx, order.ShipmozoOrderID)
	if detailErr != nil {
		_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{
			"$set": bson.M{"shipmozo_sync_at": now.Add(trackingBackoff(1)), "updated_at": now},
			"$inc": bson.M{"shipmozo_sync_failures": 1}, "$unset": bson.M{"shipmozo_sync_lease_until": ""},
		})
		log.Warn("ORDER_SYNC", "Shipmozo order detail lookup failed", "order_id", order.ID, "err", detailErr)
		return
	}
	providerStatus := strings.ToLower(strings.TrimSpace(detail.Status))
	if !strings.Contains(providerStatus, "cancel") {
		providerTotalMatches := detail.OrderTotalPaise > 0 &&
			(detail.OrderTotalPaise == order.Total || detail.OrderTotalPaise+detail.ShippingChargesPaise == order.Total)
		if !providerTotalMatches || detail.CollectableAmountPaise != order.CODAmount {
			_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{
				"$set": bson.M{
					"shipment_reconciliation_required": true,
					"shipment_reconciliation_error":    "Shipmozo order total or collectable COD does not match the local order",
					"shipmozo_provider_order_total":    detail.OrderTotalPaise,
					"shipmozo_provider_shipping":       detail.ShippingChargesPaise,
					"shipmozo_provider_collectable":    detail.CollectableAmountPaise,
					"updated_at":                       now,
				},
				"$unset": bson.M{"shipmozo_sync_lease_until": ""},
			})
			log.Error("ORDER_SYNC", "Shipmozo financial values do not match local order", "order_id", order.ID)
			return
		}
	}
	if strings.Contains(providerStatus, "cancel") {
		_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{
			"$set":   bson.M{"shipmozo_push_status": "cancelled", "updated_at": now},
			"$unset": bson.M{"shipmozo_sync_lease_until": "", "shipmozo_sync_at": ""},
		})
		return
	}
	if strings.TrimSpace(detail.AWB) == "" {
		status := providerStatus
		if status == "" || status == "new" {
			status = "awaiting_courier"
		}
		_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{
			"$set":   bson.M{"shipmozo_push_status": status, "shipmozo_sync_at": now.Add(assignmentSyncInterval), "shipmozo_sync_failures": 0, "updated_at": now},
			"$unset": bson.M{"shipmozo_sync_lease_until": ""},
		})
		return
	}

	status, terminal := normalizeProviderStatus(detail.Status)
	if status == "" {
		status = "booked"
	}
	trackingURL := shipmozoPublicTrackingURL(h.cfg.ShipmozoPublicKey, detail.AWB)
	shipment := models.Shipment{
		ID: uuid.NewString(), OrderID: order.ID, Provider: "shipmozo", AWB: detail.AWB,
		CourierName: detail.CourierName, TrackingURL: trackingURL, Status: status, ProviderStatus: detail.Status,
		NextTrackingPollAt: now, TrackingTerminal: terminal, CreatedAt: now, UpdatedAt: now,
	}
	_, insertErr := h.db.Collection("shipments").InsertOne(parent, shipment)
	if insertErr != nil && !mongo.IsDuplicateKeyError(insertErr) {
		_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{"$set": bson.M{
			"shipment_reconciliation_required": true, "shipment_reconciliation_error": insertErr.Error(), "updated_at": now,
		}})
		return
	}
	if mongo.IsDuplicateKeyError(insertErr) {
		if findErr := h.db.Collection("shipments").FindOne(parent, bson.M{"order_id": order.ID}).Decode(&shipment); findErr != nil {
			return
		}
		// Never silently replace an already-recorded AWB. A mismatch can mean the
		// courier was reassigned in Shipmozo and requires operator reconciliation.
		if strings.TrimSpace(shipment.AWB) != strings.TrimSpace(detail.AWB) {
			_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{"$set": bson.M{
				"shipment_reconciliation_required": true,
				"shipment_reconciliation_error":    "Shipmozo AWB does not match the locally recorded shipment AWB",
				"updated_at":                       now,
			}})
			return
		}
		if shipment.TrackingURL == "" {
			shipment.TrackingURL = trackingURL
			_, _ = h.db.Collection("shipments").UpdateOne(parent, bson.M{"_id": shipment.ID}, bson.M{"$set": bson.M{"tracking_url": trackingURL, "updated_at": now}})
		}
	}
	_, _ = h.db.Collection("orders").UpdateOne(parent, bson.M{"_id": order.ID}, bson.M{
		"$set":   bson.M{"shipment_id": shipment.ID, "tracking_id": shipment.AWB, "tracking_url": shipment.TrackingURL, "shipmozo_push_status": "courier_assigned", "updated_at": now},
		"$unset": bson.M{"shipmozo_sync_lease_until": "", "shipmozo_sync_at": ""},
	})
	h.updateOrderFromTracking(parent, order.ID, status, now)
	log.Info("ORDER_SYNC", "Imported manual Shipmozo courier assignment", "order_id", order.ID, "awb", shipment.AWB)
}

func (h *Handler) pollTrackingBatch(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	if !h.acquireTrackingLease(ctx) {
		return
	}
	now := time.Now()
	filter := bson.M{"provider": "shipmozo", "awb": bson.M{"$ne": ""}, "tracking_terminal": bson.M{"$ne": true}, "$or": []bson.M{{"next_tracking_poll_at": bson.M{"$lte": now}}, {"next_tracking_poll_at": bson.M{"$exists": false}}}}
	cursor, err := h.db.Collection("shipments").Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "next_tracking_poll_at", Value: 1}}).SetLimit(trackingBatchSize))
	if err != nil {
		log.Error("TRACK_POLLER", "Query failed", "err", err)
		return
	}
	var shipments []models.Shipment
	if err := cursor.All(ctx, &shipments); err != nil {
		cursor.Close(ctx)
		return
	}
	cursor.Close(ctx)
	sem := make(chan struct{}, trackingConcurrency)
	var wg sync.WaitGroup
	for _, shipment := range shipments {
		shipment := shipment
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			h.pollShipment(parent, &shipment)
		}()
	}
	wg.Wait()
}

func (h *Handler) acquireTrackingLease(ctx context.Context) bool {
	now := time.Now()
	owner := h.trackingPollerOwner
	if owner == "" {
		owner = uuid.NewString()
		h.trackingPollerOwner = owner
	}
	result := h.db.Collection("ops_leases").FindOneAndUpdate(ctx, bson.M{"_id": "shipmozo-tracking-poller", "$or": []bson.M{{"expires_at": bson.M{"$lt": now}}, {"owner": owner}}}, bson.M{"$set": bson.M{"owner": owner, "expires_at": now.Add(4 * time.Minute), "updated_at": now}}, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After))
	return result.Err() == nil
}

func (h *Handler) pollShipment(parent context.Context, shipment *models.Shipment) {
	now := time.Now()
	leaseUntil := now.Add(2 * time.Minute)
	claim, err := h.db.Collection("shipments").UpdateOne(parent, bson.M{"_id": shipment.ID, "tracking_terminal": bson.M{"$ne": true}, "$or": []bson.M{{"tracking_lease_until": bson.M{"$lt": now}}, {"tracking_lease_until": bson.M{"$exists": false}}}}, bson.M{"$set": bson.M{"tracking_lease_until": leaseUntil}})
	if err != nil || claim.MatchedCount == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	snapshot, trackErr := h.provider.Track(ctx, shipment.AWB)
	if trackErr != nil {
		h.recordTrackingFailure(parent, shipment, trackErr)
		return
	}
	_, _ = h.db.Collection("ops_anomalies").UpdateOne(parent,
		bson.M{"_id": "OPS_TRACKING_POLL_FAILED:" + shipment.ID, "active": true},
		bson.M{"$set": bson.M{"active": false, "resolved_at": now}},
	)
	status, terminal := normalizeProviderStatus(snapshot.CurrentStatus)
	events := mergeTrackingEvents(shipment.Events, snapshot.Events)
	next := now.Add(withJitter(trackingInterval(status)))
	update := bson.M{"$set": bson.M{"provider_status": snapshot.CurrentStatus, "status": status, "events": events, "est_delivery": snapshot.ExpectedDeliveryDate, "last_tracking_poll_at": now, "next_tracking_poll_at": next, "tracking_poll_failures": 0, "tracking_terminal": terminal, "updated_at": now}, "$unset": bson.M{"tracking_lease_until": ""}}
	if terminal {
		update["$unset"].(bson.M)["next_tracking_poll_at"] = ""
	}
	_, _ = h.db.Collection("shipments").UpdateOne(parent, bson.M{"_id": shipment.ID}, update)
	h.updateOrderFromTracking(parent, shipment.OrderID, status, now)
}

func (h *Handler) recordTrackingFailure(ctx context.Context, shipment *models.Shipment, trackErr error) {
	failures := shipment.TrackingPollFailures + 1
	delay := trackingBackoff(failures)
	now := time.Now()
	_, _ = h.db.Collection("shipments").UpdateOne(ctx, bson.M{"_id": shipment.ID}, bson.M{"$set": bson.M{"last_tracking_poll_at": now, "next_tracking_poll_at": now.Add(delay), "updated_at": now}, "$inc": bson.M{"tracking_poll_failures": 1}, "$unset": bson.M{"tracking_lease_until": ""}})
	log.Warn("TRACK_POLLER", "Tracking poll failed", "shipment_id", shipment.ID, "failures", failures, "next_minutes", int(delay.Minutes()), "err", trackErr)
	if failures >= 8 {
		_, _ = h.db.Collection("ops_anomalies").UpdateOne(ctx, bson.M{"_id": "OPS_TRACKING_POLL_FAILED:" + shipment.ID}, bson.M{"$set": bson.M{"event_code": "OPS_TRACKING_POLL_FAILED", "severity": "high", "resource_type": "shipment", "resource_id": shipment.ID, "summary": "Shipmozo tracking repeatedly failed", "recommendation": "Check Shipmozo availability and the AWB before manual action", "active": true, "last_seen": now}, "$setOnInsert": bson.M{"first_seen": now}, "$inc": bson.M{"occurrences": 1}}, options.Update().SetUpsert(true))
	}
}

func (h *Handler) updateOrderFromTracking(ctx context.Context, orderID, status string, now time.Time) {
	if orderID == "" {
		return
	}
	set := bson.M{"updated_at": now}
	switch status {
	case "picked_up", "in_transit":
		set["status"] = "shipped"
	case "out_for_delivery":
		set["status"] = "out_for_delivery"
	case "delivered":
		set["status"] = "delivered"
		var order models.Order
		if h.db.Collection("orders").FindOne(ctx, bson.M{"_id": orderID}).Decode(&order) == nil {
			if order.CODAmount > 0 {
				set["cod_collected"] = true
			}
			// The first delivery timestamp anchors the return window; a repeated
			// delivered event must not extend it.
			if order.DeliveredAt == nil || order.DeliveredAt.IsZero() {
				set["delivered_at"] = now
			}
		}
	case "cancelled":
		// Provider cancellation is a prerequisite for changing the local order to
		// cancelled. Record the confirmation, then let the normal cancellation
		// path release stock/coupons and initiate any refund.
		set["shipmozo_push_status"] = "cancelled"
	case "delivery_failed", "rto_in_transit":
		set["status"] = status
	case "rto_delivered":
		set["status"] = status
		set["rto_received_at"] = now
	default:
		return
	}
	_, _ = h.db.Collection("orders").UpdateOne(ctx, bson.M{"_id": orderID, "status": bson.M{"$nin": []string{"cancelled", "returned", "refunded"}}}, bson.M{"$set": set})
}

func normalizeProviderStatus(raw string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	value = strings.NewReplacer("-", "_", " ", "_").Replace(value)
	switch {
	case strings.Contains(value, "rto") && strings.Contains(value, "deliver"):
		return "rto_delivered", true
	case strings.Contains(value, "rto"):
		return "rto_in_transit", false
	case strings.Contains(value, "deliver") && !strings.Contains(value, "out_for"):
		return "delivered", true
	case strings.Contains(value, "cancel"):
		return "cancelled", true
	case strings.Contains(value, "out_for_delivery") || strings.Contains(value, "ofd"):
		return "out_for_delivery", false
	case strings.Contains(value, "ndr") || strings.Contains(value, "undeliver") || strings.Contains(value, "failed"):
		return "delivery_failed", false
	case strings.Contains(value, "picked") || strings.Contains(value, "pickup_done"):
		return "picked_up", false
	case strings.Contains(value, "transit") || strings.Contains(value, "destination_hub"):
		return "in_transit", false
	case strings.Contains(value, "pickup") || strings.Contains(value, "booked") || strings.Contains(value, "assigned"):
		return "booked", false
	default:
		return value, false
	}
}

func trackingInterval(status string) time.Duration {
	switch status {
	case "out_for_delivery":
		return 10 * time.Minute
	case "booked":
		return 10 * time.Minute
	case "in_transit", "picked_up":
		return 30 * time.Minute
	case "delivery_failed":
		return 30 * time.Minute
	case "rto_in_transit":
		return 60 * time.Minute
	default:
		return 60 * time.Minute
	}
}
func trackingBackoff(failures int) time.Duration {
	intervals := []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour}
	index := failures - 1
	if index < 0 {
		index = 0
	}
	if index >= len(intervals) {
		index = len(intervals) - 1
	}
	return intervals[index]
}
func withJitter(base time.Duration) time.Duration {
	spread := int64(base) / 10
	if spread <= 0 {
		return base
	}
	return base + time.Duration(rand.Int63n(spread*2+1)-spread)
}

func mergeTrackingEvents(existing, incoming []models.TrackingEvent) []models.TrackingEvent {
	seen := map[string]bool{}
	merged := make([]models.TrackingEvent, 0, len(existing)+len(incoming))
	for _, list := range [][]models.TrackingEvent{existing, incoming} {
		for _, event := range list {
			key := event.Status + "|" + event.Description + "|" + event.Timestamp.UTC().Format(time.RFC3339Nano)
			if !seen[key] {
				seen[key] = true
				merged = append(merged, event)
			}
		}
	}
	return merged
}
