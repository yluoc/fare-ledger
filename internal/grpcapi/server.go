// Package grpcapi serves FareService and PaymentsService over gRPC. The REST
// API is grpc-gateway placed in front of the same server (see cmd/fared), so
// both APIs use the same validation, error mapping and interceptors.
package grpcapi

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	farev1 "fareledger/gen/fare/v1"
	"fareledger/internal/ledger"
	"fareledger/internal/payments"
	"fareledger/internal/pricing"
)

type Server struct {
	farev1.UnimplementedFareServiceServer
	farev1.UnimplementedPaymentsServiceServer

	quoter   *pricing.Quoter
	cache    *pricing.Cache
	payments *payments.Service
	publish  func(context.Context, pricing.Rule) (pricing.Rule, error)
}

func New(q *pricing.Quoter, c *pricing.Cache, p *payments.Service,
	publish func(context.Context, pricing.Rule) (pricing.Rule, error)) *Server {
	return &Server{quoter: q, cache: c, payments: p, publish: publish}
}

func (s *Server) Register(g *grpc.Server) {
	farev1.RegisterFareServiceServer(g, s)
	farev1.RegisterPaymentsServiceServer(g, s)
}

// ---------------------------------------------------------------- errors

// errorMap maps each of our errors to a gRPC code and a reason string that
// programs can read. The gateway turns codes into HTTP statuses
// (InvalidArgument/FailedPrecondition 400, NotFound 404, AlreadyExists 409)
// and puts the reason in the body.
var errorMap = []struct {
	err    error
	code   codes.Code
	reason string
}{
	{ledger.ErrInvalidRequest, codes.InvalidArgument, "INVALID_REQUEST"},
	{pricing.ErrInvalid, codes.InvalidArgument, "INVALID_REQUEST"},
	{ledger.ErrCurrencyMismatch, codes.InvalidArgument, "CURRENCY_MISMATCH"},
	{pricing.ErrPromoInvalid, codes.InvalidArgument, "PROMO_INVALID"},
	{ledger.ErrAccountNotFound, codes.NotFound, "ACCOUNT_NOT_FOUND"},
	{payments.ErrChargeNotFound, codes.NotFound, "CHARGE_NOT_FOUND"},
	{pricing.ErrNoRule, codes.NotFound, "NO_PRICING_RULE"},
	{pricing.ErrQuoteNotFound, codes.NotFound, "QUOTE_NOT_FOUND"},
	{ledger.ErrIdempotencyConflict, codes.AlreadyExists, "IDEMPOTENCY_KEY_REUSED"},
	{payments.ErrQuoteUsed, codes.AlreadyExists, "QUOTE_ALREADY_CHARGED"},
	{ledger.ErrInsufficientFunds, codes.FailedPrecondition, "INSUFFICIENT_FUNDS"},
	{payments.ErrInvalidState, codes.FailedPrecondition, "INVALID_CHARGE_STATE"},
	{payments.ErrPromoRedeemed, codes.FailedPrecondition, "PROMO_ALREADY_REDEEMED"},
	{payments.ErrCaptureExceedsAuthorization, codes.FailedPrecondition, "CAPTURE_EXCEEDS_AUTHORIZATION"},
	{payments.ErrRefundExceedsCapture, codes.FailedPrecondition, "REFUND_EXCEEDS_CAPTURE"},
}

func toStatus(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, "canceled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	}
	for _, m := range errorMap {
		if errors.Is(err, m.err) {
			st, derr := status.New(m.code, err.Error()).WithDetails(&errdetails.ErrorInfo{
				Reason: m.reason, Domain: "fareledger",
			})
			if derr != nil {
				return status.Error(m.code, err.Error())
			}
			return st.Err()
		}
	}
	return err // unmapped: the interceptor logs it and returns Internal
}

// Interceptor logs every call. For errors not in errorMap (internal errors)
// it hides the error text from the caller.
func Interceptor(log *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := h(ctx, req)
		st, ok := status.FromError(err)
		if !ok {
			log.ErrorContext(ctx, "internal error", "method", info.FullMethod, "err", err)
			st = status.New(codes.Internal, "internal error")
			err = st.Err()
		}
		log.InfoContext(ctx, "rpc", "method", info.FullMethod, "code", st.Code().String(),
			"ms", time.Since(start).Milliseconds())
		return resp, err
	}
}

// ---------------------------------------------------------------- fares

func (s *Server) QuoteFare(ctx context.Context, r *farev1.QuoteFareRequest) (*farev1.Quote, error) {
	q, err := s.quoter.Quote(ctx, pricing.QuoteRequest{
		Region: r.GetRegion(), DistanceMeters: r.GetDistanceMeters(), DurationSeconds: r.GetDurationSeconds(),
		RiderID: r.GetRiderId(), PromoCode: r.GetPromoCode(),
	})
	if err != nil {
		return nil, toStatus(err)
	}
	b := q.Price.Breakdown
	return &farev1.Quote{
		Id: q.ID, Region: q.Region, RuleVersion: q.RuleVersion, Currency: q.Currency,
		RiderId: q.RiderID, DistanceMeters: q.DistanceMeters, DurationSeconds: q.DurationSeconds,
		SurgeBps: q.Price.SurgeBps,
		Breakdown: &farev1.FareBreakdown{
			BaseFare: b.BaseFare, DistanceFare: b.DistanceFare, TimeFare: b.TimeFare,
			SurgeAmount: b.SurgeAmount, BookingFee: b.BookingFee, MinimumFareAdjustment: b.MinimumAdjust,
		},
		Fare: q.Price.Fare, PromoCode: q.PromoCode, Discount: q.Price.Discount, Total: q.Price.Total,
		ExpiresAtUnix: q.ExpiresAt.Unix(),
	}, nil
}

func ruleToProto(r pricing.Rule) *farev1.PricingRule {
	return &farev1.PricingRule{
		Region: r.Region, Version: r.Version, Currency: r.Currency, BaseFare: r.BaseFare,
		PerKm: r.PerKm, PerMinute: r.PerMinute, MinimumFare: r.MinimumFare, BookingFee: r.BookingFee,
		MaxSurgeBps: r.MaxSurgeBps, CommissionBps: r.CommissionBps, EffectiveFromUnix: r.EffectiveFrom.Unix(),
	}
}

func (s *Server) PublishPricingRule(ctx context.Context, r *farev1.PublishPricingRuleRequest) (*farev1.PricingRule, error) {
	in := r.GetRule()
	if in == nil {
		return nil, status.Error(codes.InvalidArgument, "rule is required")
	}
	rule := pricing.Rule{
		Region: in.GetRegion(), Currency: in.GetCurrency(), BaseFare: in.GetBaseFare(),
		PerKm: in.GetPerKm(), PerMinute: in.GetPerMinute(), MinimumFare: in.GetMinimumFare(),
		BookingFee: in.GetBookingFee(), MaxSurgeBps: in.GetMaxSurgeBps(), CommissionBps: in.GetCommissionBps(),
	}
	if in.GetEffectiveFromUnix() != 0 {
		rule.EffectiveFrom = time.Unix(in.GetEffectiveFromUnix(), 0)
	}
	out, err := s.publish(ctx, rule)
	if err != nil {
		return nil, toStatus(err)
	}
	return ruleToProto(out), nil
}

func (s *Server) GetPricingRule(_ context.Context, r *farev1.GetPricingRuleRequest) (*farev1.PricingRule, error) {
	rule, ok := s.cache.Snapshot().Rule(r.GetRegion(), time.Now())
	if !ok {
		return nil, toStatus(pricing.ErrNoRule)
	}
	return ruleToProto(rule), nil
}

// ---------------------------------------------------------------- payments

var stateToProto = map[payments.State]farev1.ChargeState{
	payments.StateAuthorized: farev1.ChargeState_CHARGE_STATE_AUTHORIZED,
	payments.StateCaptured:   farev1.ChargeState_CHARGE_STATE_CAPTURED,
	payments.StateVoided:     farev1.ChargeState_CHARGE_STATE_VOIDED,
}

func chargeToProto(c *payments.Charge) *farev1.Charge {
	return &farev1.Charge{
		Id: c.ID, State: stateToProto[c.State], RiderId: c.RiderID, WalletAccountId: c.WalletAccountID,
		QuoteId: c.QuoteID, Currency: c.Currency, Fare: c.Fare, Discount: c.Discount,
		AuthorizedAmount: c.Authorized, CapturedFare: c.CapturedFare, CapturedAmount: c.CapturedAmount,
		RefundedAmount: c.Refunded, DriverAccountId: c.DriverAccountID,
		CreatedAtUnix: c.CreatedAt.Unix(), Replayed: c.Replayed,
	}
}

func chargeResult(c *payments.Charge, err error) (*farev1.Charge, error) {
	if err != nil {
		return nil, toStatus(err)
	}
	return chargeToProto(c), nil
}

func (s *Server) Authorize(ctx context.Context, r *farev1.AuthorizeRequest) (*farev1.Charge, error) {
	return chargeResult(s.payments.Authorize(ctx, payments.AuthorizeRequest{
		IdempotencyKey: r.GetIdempotencyKey(), QuoteID: r.GetQuoteId(),
		RiderID: r.GetRiderId(), WalletAccountID: r.GetWalletAccountId(),
	}))
}

func (s *Server) Capture(ctx context.Context, r *farev1.CaptureRequest) (*farev1.Charge, error) {
	return chargeResult(s.payments.Capture(ctx, r.GetChargeId(), r.GetDriverAccountId(), r.GetFinalFare()))
}

func (s *Server) Void(ctx context.Context, r *farev1.VoidRequest) (*farev1.Charge, error) {
	return chargeResult(s.payments.Void(ctx, r.GetChargeId()))
}

func (s *Server) GetCharge(ctx context.Context, r *farev1.GetChargeRequest) (*farev1.Charge, error) {
	return chargeResult(s.payments.Get(ctx, r.GetChargeId()))
}

func (s *Server) Refund(ctx context.Context, r *farev1.RefundRequest) (*farev1.ChargeRefund, error) {
	ref, err := s.payments.Refund(ctx, r.GetChargeId(), r.GetIdempotencyKey(), r.GetAmount())
	if err != nil {
		return nil, toStatus(err)
	}
	return &farev1.ChargeRefund{Id: ref.ID, ChargeId: ref.ChargeID, Amount: ref.Amount,
		ChargeRefundedTotal: ref.ChargeTotal, Replayed: ref.Replayed}, nil
}

func (s *Server) Payout(ctx context.Context, r *farev1.PayoutRequest) (*farev1.PayoutResponse, error) {
	tx, err := s.payments.Payout(ctx, r.GetIdempotencyKey(), r.GetDriverAccountId(), r.GetAmount())
	if err != nil {
		return nil, toStatus(err)
	}
	return &farev1.PayoutResponse{LedgerTransactionId: tx.ID, Replayed: tx.Replayed}, nil
}
