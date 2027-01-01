package euicc

import (
	"context"

	"github.com/damonto/sigmo/internal/pkg/lpa"
)

func (s *Service) SecureElements(ctx context.Context, modemID string) (*SEsResponse, error) {
	device, err := s.registry.Find(ctx, modemID)
	if err != nil {
		return nil, err
	}
	return lpa.ReadInventory(ctx, device, s.registry, s.euicc.Get)
}
