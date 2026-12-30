package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rancher/norman/objectclient/dynamic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/rest"
)

func TestNewAPIExtClientDecodesProtobuf(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, apiext.AddToScheme(scheme))
	codecs := serializer.NewCodecFactory(scheme)

	var contentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType = runtime.ContentTypeJSON
		if strings.HasPrefix(r.Header.Get("Accept"), runtime.ContentTypeProtobuf) {
			contentType = runtime.ContentTypeProtobuf
		}
		info, _ := runtime.SerializerInfoForMediaType(codecs.SupportedMediaTypes(), contentType)
		w.Header().Set("Content-Type", contentType)
		_ = codecs.EncoderForVersion(info.Serializer, apiext.SchemeGroupVersion).Encode(&apiext.CustomResourceDefinitionList{}, w)
	}))
	defer server.Close()

	cfg := rest.Config{Host: server.URL}
	cfg.NegotiatedSerializer = dynamic.NegotiatedSerializer

	client, err := newAPIExtClient(cfg)
	require.NoError(t, err)

	_, err = client.ApiextensionsV1().CustomResourceDefinitions().List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, runtime.ContentTypeProtobuf, contentType)
}
