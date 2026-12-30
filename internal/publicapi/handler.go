package publicapi

import (
	"context"
	"net/http"

	middleware "github.com/oapi-codegen/nethttp-middleware"
)

type service struct{}

func (service) GetFixture(ctx context.Context, request GetFixtureRequestObject) (GetFixtureResponseObject, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return GetFixture200JSONResponse{Count: request.Params.Count}, nil
}

func invalid(w http.ResponseWriter) {
	problem := GetFixture400ApplicationProblemPlusJSONResponse{
		Type: "https://medcation.care/problems/invalid-count", Title: "Invalid count", Status: 400, Code: "INVALID_COUNT",
	}
	_ = problem.VisitGetFixtureResponse(w)
}

func New() (http.Handler, error) {
	spec, err := GetSwagger()
	if err != nil {
		return nil, err
	}
	if err := spec.Validate(context.Background()); err != nil {
		return nil, err
	}
	validate := middleware.OapiRequestValidatorWithOptions(spec, &middleware.Options{
		ErrorHandlerWithOpts: func(_ context.Context, _ error, w http.ResponseWriter, _ *http.Request, _ middleware.ErrorHandlerOpts) {
			invalid(w)
		},
	})
	badRequest := func(w http.ResponseWriter, _ *http.Request, _ error) { invalid(w) }
	strict := NewStrictHandlerWithOptions(service{}, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  badRequest,
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusInternalServerError) },
	})
	handler := HandlerWithOptions(strict, ChiServerOptions{ErrorHandlerFunc: badRequest})
	return validate(handler), nil
}
