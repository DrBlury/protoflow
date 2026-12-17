package aws

import (
	"context"
	"fmt"
	"testing"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill-aws/sns"
	"github.com/ThreeDotsLabs/watermill-aws/sqs"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	amazonsns "github.com/aws/aws-sdk-go-v2/service/sns"
	amazonsqs "github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go"
	"github.com/stretchr/testify/require"
)

type failedLookup struct{ err error }

func (l failedLookup) ResolveQueueUrl(context.Context, sqs.ResolveQueueUrlParams) (sqs.QueueUrlResolverResult, error) {
	return sqs.QueueUrlResolverResult{}, l.err
}

func TestQueueLookupErrors(t *testing.T) {
	const missing = "AWS.SimpleQueueService.NonExistentQueue"
	for _, code := range []string{missing, "AccessDenied", "InvalidAddress", "ThrottlingException"} {
		cause := &smithy.GenericAPIError{Code: code, Message: missing}
		r := queueResolver{failedLookup{fmt.Errorf("lookup: %w", cause)}}
		result, err := r.ResolveQueueUrl(t.Context(), sqs.ResolveQueueUrlParams{Topic: "orders"})
		if code == missing {
			require.NoError(t, err)
			require.Equal(t, sqs.QueueName("orders"), result.QueueName)
			require.Equal(t, aws.Bool(false), result.Exists)
		} else {
			require.ErrorIs(t, err, cause)
			require.Nil(t, result.Exists)
		}
	}
}

func TestPartialStaticCredentials(t *testing.T) {
	for _, cfg := range []*mockConfig{{awsAccessKeyID: "only"}, {awsSecretAccessKey: "only"}} {
		_, err := Build(t.Context(), cfg, watermill.NopLogger{})
		require.ErrorContains(t, err, "both static credential fields")
		require.NotContains(t, err.Error(), "only")
	}
}

// Inspect all three real SDK clients without making any network requests.
func TestEndpointSelection(t *testing.T) {
	loader, pub, sub := DefaultConfigLoader, PublisherFactory, SubscriberFactory
	t.Cleanup(func() {
		DefaultConfigLoader, PublisherFactory, SubscriberFactory = loader, pub, sub
	})
	DefaultConfigLoader = func(context.Context, ...func(*awsconfig.LoadOptions) error) (aws.Config, error) {
		return aws.Config{Region: "us-east-1", BaseEndpoint: aws.String("https://sdk.example")}, nil
	}
	var urls []string
	PublisherFactory = func(c sns.PublisherConfig, _ watermill.LoggerAdapter) (message.Publisher, error) {
		client := amazonsns.NewFromConfig(c.AWSConfig, c.OptFns...)
		urls = append(urls, aws.ToString(client.Options().BaseEndpoint))
		return &mockPublisher{}, nil
	}
	SubscriberFactory = func(s sns.SubscriberConfig, q sqs.SubscriberConfig, _ watermill.LoggerAdapter) (message.Subscriber, error) {
		snsClient := amazonsns.NewFromConfig(s.AWSConfig, s.OptFns...)
		sqsClient := amazonsqs.NewFromConfig(q.AWSConfig, q.OptFns...)
		urls = append(urls, aws.ToString(snsClient.Options().BaseEndpoint), aws.ToString(sqsClient.Options().BaseEndpoint))
		return &mockSubscriber{}, nil
	}
	for endpoint, want := range map[string]string{
		"":                        "https://sdk.example",
		"http://127.0.0.1:4566":   "http://127.0.0.1:4566",
		"https://[::1]:8000/test": "https://[::1]:8000/test",
	} {
		urls = nil
		_, err := Build(t.Context(), &mockConfig{awsAccountID: "123456789012", awsEndpoint: endpoint}, watermill.NopLogger{})
		require.NoError(t, err)
		require.Equal(t, []string{want, want, want}, urls)
	}
}

func TestInvalidEndpointRejectedBeforeLoadingCredentials(t *testing.T) {
	orig := DefaultConfigLoader
	t.Cleanup(func() { DefaultConfigLoader = orig })
	DefaultConfigLoader = func(context.Context, ...func(*awsconfig.LoadOptions) error) (aws.Config, error) {
		t.Fatal("loaded SDK config for an invalid endpoint")
		return aws.Config{}, nil
	}
	for _, endpoint := range []string{
		"localhost:4566", "/relative", "file:///test", "http://:4566",
		"https://user:private@example.org", "https://example.org?token=private",
		"https://example.org#private", "https://example.org/%zz-private", "http://example.org:90000",
	} {
		_, err := Build(t.Context(), &mockConfig{awsEndpoint: endpoint}, watermill.NopLogger{})
		require.ErrorContains(t, err, "endpoint")
		require.NotContains(t, err.Error(), "private")
	}
}
