package runtime

import (
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
)

// RegisterJSONHandler converts the typed JSON handler into a Watermill handler and registers it.
func RegisterJSONHandler[T any, O any](svc *Service, cfg handlerpkg.JSONHandlerRegistration[T, O]) error {
	return registerJSONHandler(svc, cfg, nil)
}

func RegisterJSONRoutes[T any, O any](svc *Service, routes Routes, cfg handlerpkg.JSONHandlerRegistration[T, O]) error {
	return registerJSONHandler(svc, cfg, &routes)
}

func registerJSONHandler[T any, O any](svc *Service, cfg handlerpkg.JSONHandlerRegistration[T, O], routes *Routes) error {
	if svc == nil {
		return errspkg.ErrServiceRequired
	}

	wrapped, err := handlerpkg.BuildJSONHandler(cfg.Handler, svc.Logger)
	if err != nil {
		return err
	}

	check, err := handlerpkg.JSONInputCheck[T]()
	if err != nil {
		return err
	}
	return svc.registerHandler(handlerRegistration{
		checkInput:          check,
		Name:                cfg.Name,
		ConsumeQueue:        cfg.ConsumeQueue,
		PublishQueue:        cfg.PublishQueue,
		Handler:             wrapped,
		skipProtoValidation: true,
		routes:              routes,
	})
}
