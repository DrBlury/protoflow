package cloudevents

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEventReservedExtensions(t *testing.T) {
	original := NewWithID("job-27", "job.ready", "billing", "payload")
	for _, k := range []string{
		"id", "type", "source", "specversion", "time", "subject", "dataschema",
		"datacontenttype", "data", "data_base64", "ce_id", "ce_source", "ce_type",
		"ce_specversion", "ce_time", "ce_subject", "ce_dataschema", "ce_datacontenttype",
	} {
		t.Run(k, func(t *testing.T) {
			e := original.WithExtension(k, "replacement")
			require.ErrorContains(t, e.Validate(), k)
			_, err := json.Marshal(e)
			require.ErrorContains(t, err, k)
		})
	}
	require.Empty(t, original.Extensions)
	valid := original.WithExtension("part", "wheel").WithExtension(ExtAttempt, 2)
	require.NoError(t, valid.Validate())
	data, err := json.Marshal(valid)
	require.NoError(t, err)
	var got Event
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, "job-27", got.ID)
	require.Equal(t, "wheel", got.GetExtensionString("part"))
	require.Equal(t, 2, GetAttempt(got))
}

func TestEventBinaryPayload(t *testing.T) {
	encoded, bad := "AP8=", "not valid!"
	e := NewWithID("job-28", "job.ready", "billing", nil)
	e.DataBase64 = &encoded
	require.NoError(t, e.Validate())
	wire, err := json.Marshal(e)
	require.NoError(t, err)
	var decoded Event
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, &encoded, decoded.DataBase64)
	require.Nil(t, decoded.Data)
	for _, raw := range []string{
		`{"data":false,"data_base64":"AP8="}`,
		`{"data":null,"data_base64":"AP8="}`,
		`{"data_base64":"not valid!"}`,
		`{"data_base64":null}`,
		`{"ce_id":"rewritten"}`,
	} {
		require.Error(t, json.Unmarshal([]byte(raw), &decoded), raw)
		require.Equal(t, e.ID, decoded.ID, "failed decode must not change earlier value")
	}
	e.Data = "other"
	require.ErrorContains(t, e.Validate(), "data_base64")
	_, err = json.Marshal(e)
	require.ErrorContains(t, err, "data_base64")
	e.Data, e.DataBase64 = nil, &bad
	require.ErrorContains(t, e.Validate(), "data_base64")
	_, err = json.Marshal(e)
	require.ErrorContains(t, err, "data_base64")
}
