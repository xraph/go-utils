package http

import (
	"io"
	gohttp "net/http"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every request type in this file keeps its body fields in an embedded
// struct and has none at the top level. BindRequest used to look for body
// tags at the top level only, so it never read the body for these types. The
// handler got zero values, with no error unless a field was required.

type EmbeddedInput struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type valueEmbedRequest struct {
	EmbeddedInput
}

func TestBindRequest_EmbeddedBodyByValue(t *testing.T) {
	c := newMassAssignCtx(t, "/items", "application/json",
		`{"name":"n","count":3}`, nil, nil)

	var req valueEmbedRequest
	require.NoError(t, c.BindRequest(&req))

	assert.Equal(t, "n", req.Name)
	assert.Equal(t, 3, req.Count)
}

type pointerEmbedRequest struct {
	*EmbeddedInput
}

func TestBindRequest_EmbeddedBodyByPointer(t *testing.T) {
	t.Run("nil pointer", func(t *testing.T) {
		c := newMassAssignCtx(t, "/items", "application/json",
			`{"name":"n","count":3}`, nil, nil)

		var req pointerEmbedRequest
		require.NoError(t, c.BindRequest(&req))

		require.NotNil(t, req.EmbeddedInput)
		assert.Equal(t, "n", req.Name)
		assert.Equal(t, 3, req.Count)
	})

	t.Run("caller supplied pointer", func(t *testing.T) {
		c := newMassAssignCtx(t, "/items", "application/json",
			`{"name":"n"}`, nil, nil)

		req := pointerEmbedRequest{EmbeddedInput: &EmbeddedInput{Count: 9}}
		require.NoError(t, c.BindRequest(&req))

		assert.Equal(t, "n", req.Name)
		assert.Equal(t, 9, req.Count, "a field the body leaves out keeps the caller's value")
	})
}

type MiddleInput struct {
	*EmbeddedInput
}

type nestedEmbedRequest struct {
	MiddleInput
}

func TestBindRequest_EmbeddedBodyNested(t *testing.T) {
	c := newMassAssignCtx(t, "/items", "application/json",
		`{"name":"n","count":3}`, nil, nil)

	var req nestedEmbedRequest
	require.NoError(t, c.BindRequest(&req))

	require.NotNil(t, req.EmbeddedInput)
	assert.Equal(t, "n", req.Name)
	assert.Equal(t, 3, req.Count)
}

type hiddenInput struct {
	Name string `json:"name"`
}

type unexportedValueEmbedRequest struct {
	hiddenInput

	ID string `path:"id"`
}

// encoding/json fills the exported fields of an unexported embedded struct,
// so they count as body fields.
func TestBindRequest_EmbeddedBodyUnexportedStruct(t *testing.T) {
	c := newMassAssignCtx(t, "/items/i1", "application/json",
		`{"name":"n","ID":"other"}`, map[string]string{"id": "i1"}, nil)

	var req unexportedValueEmbedRequest
	require.NoError(t, c.BindRequest(&req))

	assert.Equal(t, "i1", req.ID)
	assert.Equal(t, "n", req.Name)
}

type embedWithPathRequest struct {
	EmbeddedInput

	ID string `path:"id"`
}

// The shape that surfaced the bug: a service input embedded next to a path
// parameter.
func TestBindRequest_EmbeddedBodyWithPathField(t *testing.T) {
	c := newMassAssignCtx(t, "/items/i1", "application/json",
		`{"name":"n","count":3,"ID":"other"}`, map[string]string{"id": "i1"}, nil)

	var req embedWithPathRequest
	require.NoError(t, c.BindRequest(&req))

	assert.Equal(t, "i1", req.ID, "path value must win over the body")
	assert.Equal(t, "n", req.Name)
	assert.Equal(t, 3, req.Count)
}

type ScopedInput struct {
	TenantID string `path:"tenantId"`
	DryRun   bool   `optional:"true"    query:"dryRun"`
	UserID   string `header:"X-User-Id" json:"user_id" optional:"true"`
	Name     string `json:"name"`
}

type embeddedScopeRequest struct {
	ScopedInput
}

type embeddedScopePointerRequest struct {
	*ScopedInput
}

// Reading the body for these types must not open a way around parameter
// isolation: the parameters sit in the same embedded struct the decoder now
// writes to.
func TestBindRequest_EmbeddedBodyCannotOverwriteEmbeddedParams(t *testing.T) {
	const body = `{"TenantID":"victim","tenantid":"victim","DryRun":true,"user_id":"admin","UserID":"admin","name":"n"}`

	params := map[string]string{"tenantId": "t1"}

	t.Run("value embed", func(t *testing.T) {
		c := newMassAssignCtx(t, "/tenants/t1?dryRun=false", "application/json", body,
			params, map[string]string{"X-User-Id": "rex"})

		var req embeddedScopeRequest
		require.NoError(t, c.BindRequest(&req))

		assert.Equal(t, "t1", req.TenantID)
		assert.False(t, req.DryRun)
		assert.Equal(t, "rex", req.UserID)
		assert.Equal(t, "n", req.Name)
	})

	t.Run("pointer embed", func(t *testing.T) {
		c := newMassAssignCtx(t, "/tenants/t1?dryRun=false", "application/json", body,
			params, map[string]string{"X-User-Id": "rex"})

		var req embeddedScopePointerRequest
		require.NoError(t, c.BindRequest(&req))

		require.NotNil(t, req.ScopedInput)
		assert.Equal(t, "t1", req.TenantID)
		assert.False(t, req.DryRun)
		assert.Equal(t, "rex", req.UserID)
		assert.Equal(t, "n", req.Name)
	})

	t.Run("absent parameters stay empty", func(t *testing.T) {
		c := newMassAssignCtx(t, "/tenants/t1", "application/json", body, params, nil)

		var req embeddedScopeRequest
		require.NoError(t, c.BindRequest(&req))

		assert.False(t, req.DryRun)
		assert.Empty(t, req.UserID)
		assert.Equal(t, "n", req.Name)
	})
}

// An embedded body is held to the same rules as a top level one: empty and
// malformed bodies are errors on methods that carry a body and are ignored on
// those that do not.
func TestBindRequest_EmbeddedBodyErrors(t *testing.T) {
	for _, method := range []string{gohttp.MethodPost, gohttp.MethodPut, gohttp.MethodPatch} {
		for name, body := range map[string]string{"empty": "", "malformed": `{"name":`} {
			t.Run(method+" "+name, func(t *testing.T) {
				c := newMassAssignCtx(t, "/items", "application/json", body, nil, nil)
				c.request.Method = method

				var req valueEmbedRequest
				require.ErrorContains(t, c.BindRequest(&req), "failed to bind body")
			})
		}
	}

	type optionalInput struct {
		Name string `json:"name,omitempty"`
	}

	type request struct {
		optionalInput
	}

	for _, method := range []string{gohttp.MethodGet, gohttp.MethodHead, gohttp.MethodDelete} {
		t.Run(method+" empty", func(t *testing.T) {
			c := newMassAssignCtx(t, "/items", "", "", nil, nil)
			c.request.Method = method

			var req request
			require.NoError(t, c.BindRequest(&req))
		})
	}
}

func TestBindRequest_EmbeddedBodyFormEncoded(t *testing.T) {
	const contentType = "application/x-www-form-urlencoded"

	t.Run("no form tags", func(t *testing.T) {
		c := newMassAssignCtx(t, "/items", contentType, "name=n&count=3", nil, nil)

		var req valueEmbedRequest
		require.ErrorContains(t, c.BindRequest(&req), "no field is tagged")
	})

	t.Run("form tags in the embed", func(t *testing.T) {
		type Input struct {
			Name string `form:"name" json:"name"`
		}

		type request struct {
			Input
		}

		c := newMassAssignCtx(t, "/items", contentType, "name=n", nil, nil)

		var req request
		require.NoError(t, c.BindRequest(&req))
		assert.Equal(t, "n", req.Name)
	})
}

// RecursiveEmpty embeds a pointer to itself and has nothing for the body.
type RecursiveEmpty struct {
	*RecursiveEmpty

	ID string `path:"id"`
}

type RecursiveA struct {
	*RecursiveB
}

// RecursiveB closes a cycle with RecursiveA and carries a body field after it.
type RecursiveB struct {
	*RecursiveA

	Name string `json:"name"`
}

func TestStructHasBodyFields(t *testing.T) {
	type ParamsOnly struct {
		ID string `path:"id"`
	}

	type Both struct {
		ID string `json:"id" path:"id"`
	}

	tests := []struct {
		name string
		typ  reflect.Type
		want bool
	}{
		{"top level json", reflect.TypeFor[EmbeddedInput](), true},
		{"top level body", reflect.TypeFor[struct {
			Raw string `body:"raw"`
		}](), true},
		{"value embed", reflect.TypeFor[valueEmbedRequest](), true},
		{"pointer embed", reflect.TypeFor[pointerEmbedRequest](), true},
		{"nested embed", reflect.TypeFor[nestedEmbedRequest](), true},
		{"unexported struct embed", reflect.TypeFor[unexportedValueEmbedRequest](), true},
		{"named embed", reflect.TypeFor[struct {
			ParamsOnly `json:"scope"`
		}](), true},
		{"cycle with a body field", reflect.TypeFor[RecursiveA](), true},

		{"embed with parameters only", reflect.TypeFor[struct{ ParamsOnly }](), false},
		{"embed whose json field is a parameter", reflect.TypeFor[struct{ Both }](), false},
		{"cycle without a body field", reflect.TypeFor[RecursiveEmpty](), false},
		{"embed with a path tag", reflect.TypeFor[struct {
			EmbeddedInput `path:"x"`
		}](), false},
		{"embed with a query tag", reflect.TypeFor[struct {
			EmbeddedInput `query:"x"`
		}](), false},
		{"embed with a header tag", reflect.TypeFor[struct {
			EmbeddedInput `header:"x"`
		}](), false},
		{"embed with a form tag", reflect.TypeFor[struct {
			EmbeddedInput `form:"x"`
		}](), false},
		{"embed the decoder skips", reflect.TypeFor[struct {
			EmbeddedInput `json:"-"`
		}](), false},
		// The decoder cannot allocate this one, and collectParamFields does
		// not look inside it.
		{"unexported pointer embed", reflect.TypeFor[struct{ *hiddenInput }](), false},
		{"named struct field is not flattened", reflect.TypeFor[struct {
			Input EmbeddedInput
		}](), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, structHasBodyFields(tt.typ))
		})
	}
}

// A request type with nothing for the body leaves the body unread, so the
// handler can still consume it.
func TestBindRequest_EmbeddedParamsOnlyLeaveBodyUnread(t *testing.T) {
	type request struct {
		TenantScope
	}

	c := newMassAssignCtx(t, "/tenants/t1", "application/json", `not json`,
		map[string]string{"tenantId": "t1"}, nil)

	var req request
	require.NoError(t, c.BindRequest(&req))
	assert.Equal(t, "t1", req.TenantID)

	rest, err := io.ReadAll(c.request.Body)
	require.NoError(t, err)
	assert.Equal(t, "not json", string(rest))
}
