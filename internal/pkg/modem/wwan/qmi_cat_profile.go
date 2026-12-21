package wwan

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/damonto/wwan-go/qcom"
	"github.com/damonto/wwan-go/qcom/idl/cat2"
)

func configureQMICAT(ctx context.Context, imei string, cat *qcom.CAT, profile CATProfile) (bool, error) {
	if len(profile.Data) == 0 && profile.EventMask == 0 && profile.FullFunctionMask == 0 {
		return false, nil
	}
	config, err := cat.Configuration(ctx)
	if err != nil {
		return false, fmt.Errorf("read QMI CAT configuration: %w", err)
	}
	profileChanged := !equalCATProfile(config.CustomProfile, profile.Data)
	configurationChanged := config.Mode != cat2.ConfigModeCustomRaw || profileChanged
	if configurationChanged {
		slog.Info(
			"set QMI CAT configuration",
			"imei", imei,
			"from", config.Mode,
			"to", cat2.ConfigModeCustomRaw,
			"profileChanged", profileChanged,
		)
		if err := cat.SetConfiguration(ctx, qcom.CATConfiguration{
			Mode:          cat2.ConfigModeCustomRaw,
			CustomProfile: slices.Clone(profile.Data),
		}); err != nil {
			return false, fmt.Errorf("set QMI CAT CustomRaw mode: %w", err)
		}
	}
	return configurationChanged, nil
}

func equalCATProfile(current, wanted []byte) bool {
	// Qualcomm reports its fixed-size profile buffer, including zero padding.
	return slices.Equal(
		bytes.TrimRight(current, "\x00"),
		bytes.TrimRight(wanted, "\x00"),
	)
}
