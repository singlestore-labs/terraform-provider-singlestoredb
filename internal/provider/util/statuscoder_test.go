package util_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/config"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/require"
)

func TestStatusOK_StatusCodes(t *testing.T) {
	input := management.GetV2RegionsResponse{
		Body: []byte("foo-bar-buzz-yes"),
	}
	result := util.StatusOK(input, nil)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, string(input.Body))

	result = util.StatusOK(&input, nil)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, string(input.Body), "should deref pointer")

	ierr := errors.New("foo")
	result = util.StatusOK(nil, ierr)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, ierr.Error())

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusUnauthorized},
	}, nil)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, config.InvalidAPIKeyErrorDetail)
	require.NotContains(t, result.Detail, config.CreditsErrorDetail)
	require.NotContains(t, result.Detail, config.AccessNotAuthorizedErrorDetail)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusForbidden},
		Body:         []byte("error creating workspace group (group): no active plan found for project"),
	}, nil)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, config.CreditsErrorDetail)
	require.NotContains(t, result.Detail, config.InvalidAPIKeyErrorDetail)
	require.NotContains(t, result.Detail, config.AccessNotAuthorizedErrorDetail)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusForbidden},
		Body:         []byte("Access to organization is not authorized"),
	}, nil)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, config.AccessNotAuthorizedErrorDetail)
	require.Contains(t, result.Detail, "Access to organization is not authorized")
	require.NotContains(t, result.Detail, config.InvalidAPIKeyErrorDetail)
	require.NotContains(t, result.Detail, config.CreditsErrorDetail)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusForbidden},
	}, nil)
	require.NotNil(t, result)
	require.NotContains(t, result.Detail, config.InvalidAPIKeyErrorDetail)
	require.NotContains(t, result.Detail, config.CreditsErrorDetail)
	require.NotContains(t, result.Detail, config.AccessNotAuthorizedErrorDetail)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusBadRequest},
		Body:         []byte("name: the length must be between 1 and 32"),
	}, nil)
	require.NotNil(t, result)
	require.Contains(t, result.Detail, "the length must be between 1 and 32")
	require.NotContains(t, result.Detail, config.InvalidAPIKeyErrorDetail)
	require.NotContains(t, result.Detail, config.CreditsErrorDetail)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusNotFound},
	}, nil)
	require.NotNil(t, result)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusNotFound},
	}, nil, util.ReturnNilOnNotFound)
	require.Nil(t, result)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusInternalServerError},
	}, nil, util.ReturnNilOnNotFound)
	require.NotNil(t, result)

	result = util.StatusOK(management.GetV2RegionsResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusOK},
	}, nil)
	require.Nil(t, result)
}

type statusCoderNotStruct int

func (sc statusCoderNotStruct) StatusCode() int {
	return int(sc)
}

type statusCoderWithoutBody struct {
	Code int
}

func (sc statusCoderWithoutBody) StatusCode() int {
	return sc.Code
}

func TestMaybeBody(t *testing.T) {
	require.Empty(t, util.MaybeBody(statusCoderNotStruct(0)))
	require.Empty(t, util.MaybeBody(statusCoderWithoutBody{Code: 0}))
	body := "buzz"
	require.Equal(t, body, util.MaybeBody(management.GetV2RegionsResponse{
		Body: []byte(body),
	}))
}

type statusCode int

func (c statusCode) StatusCode() int { return int(c) }

func TestMayHaveBeenApplied(t *testing.T) {
	t.Parallel()

	require.True(t, util.MayHaveBeenApplied(nil, errors.New("giving up after 5 attempts")))
	for code, want := range map[int]bool{
		http.StatusRequestTimeout:      true,
		http.StatusConflict:            true,
		http.StatusTooManyRequests:     true,
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusCreated:             true,
		http.StatusBadRequest:          false,
		http.StatusUnauthorized:        false,
		http.StatusForbidden:           false,
		http.StatusNotFound:            false,
		http.StatusUnprocessableEntity: false,
		http.StatusNotImplemented:      false,
	} {
		require.Equal(t, want, util.MayHaveBeenApplied(statusCode(code), nil), http.StatusText(code))
	}
}
