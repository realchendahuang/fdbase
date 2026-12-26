package apibridge

import (
	"context"
	"time"

	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/modules/devstudio"
)

type authOAuthChallengeAdapter struct {
	svc *auth.Service
}

// NewMCPOAuthChallengeStore adapts core auth.Service's HA-safe `auth_challenges` table to
// devstudio.OAuthChallengeStore without introducing cross-owner SQL in devstudio.
func NewMCPOAuthChallengeStore(svc *auth.Service) devstudio.OAuthChallengeStore {
	if svc == nil {
		return nil
	}
	return authOAuthChallengeAdapter{svc: svc}
}

func (a authOAuthChallengeAdapter) CreateChallenge(ctx context.Context, in devstudio.OAuthChallengeCreateInput) (string, time.Time, error) {
	return a.svc.CreateChallenge(ctx, auth.CreateChallengeInput{
		Kind:          in.Kind,
		RawCode:       in.RawCode,
		OrgID:         in.OrgID,
		UserID:        in.UserID,
		Origin:        in.Origin,
		CodeChallenge: in.CodeChallenge,
		Payload:       in.Payload,
		TTL:           in.TTL,
	})
}

func (a authOAuthChallengeAdapter) ConsumeChallenge(ctx context.Context, kind, rawCode, expectedOrigin string) (devstudio.OAuthChallengeRecord, error) {
	ch, err := a.svc.ConsumeChallenge(ctx, kind, rawCode, expectedOrigin)
	if err != nil {
		return devstudio.OAuthChallengeRecord{}, err
	}
	return devstudio.OAuthChallengeRecord{
		Kind:          ch.Kind,
		OrgID:         ch.OrgID,
		UserID:        ch.UserID,
		Origin:        ch.Origin,
		CodeChallenge: ch.CodeChallenge,
		Payload:       ch.Payload,
		ExpiresAt:     ch.ExpiresAt,
	}, nil
}
