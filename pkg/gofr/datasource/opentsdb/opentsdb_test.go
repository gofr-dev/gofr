package opentsdb

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/mock/gomock"
)

var (
	errConnection    = errors.New("connection error")
	errRequestFailed = errors.New("request failed")
)

func TestUseMetricsRegistersMetrics(t *testing.T) {
	ctrl := gomock.NewController(t)
	client := New(Config{Host: "localhost:4242"})

	mockMetrics := NewMockMetrics(ctrl)
	mockMetrics.EXPECT().NewHistogram(opentsdbOperationDurationName, gomock.Any(), gomock.Any()).Times(1)
	mockMetrics.EXPECT().NewCounter(opentsdbOperationTotalName, gomock.Any()).Times(1)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()

	mockLogger := NewMockLogger(ctrl)
	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()

	client.UseLogger(mockLogger)
	client.UseMetrics(mockMetrics)
	client.Connect()
}

func TestSendOperationStatsEmitsMetrics(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockMetrics := NewMockMetrics(ctrl)
	mockLogger := NewMockLogger(ctrl)

	mockLogger.EXPECT().Debug(gomock.Any()).Times(1)
	mockMetrics.EXPECT().RecordHistogram(gomock.Any(), opentsdbOperationDurationName, gomock.Any(), gomock.Any()).Times(1)
	mockMetrics.EXPECT().IncrementCounter(gomock.Any(), opentsdbOperationTotalName, gomock.Any()).Times(1)

	status := statusSuccess
	message := "ok"

	sendOperationStats(context.Background(), mockLogger, mockMetrics, "localhost:4242", time.Now(), "Query", &status, &message, nil)
}

func TestSendRequestSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	mockResponse := http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`["sum","avg"]`)),
	}

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&mockResponse, nil).
		Times(1)

	parsedResp := AggregatorsResponse{}

	err := client.sendRequest(context.Background(), "GET", "http://localhost:4242/aggregators", "", &parsedResp)

	require.NoError(t, err)
	assert.Equal(t, []string{"sum", "avg"}, parsedResp.Aggregators)
}

func TestSendRequestFailure(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(nil, errRequestFailed).
		Times(1)

	parsedResp := AggregatorsResponse{}

	err := client.sendRequest(context.Background(), "GET", "http://localhost:4242/aggregators", "", &parsedResp)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "request failed")
}

func TestGetCustomParser(t *testing.T) {
	client, _ := setOpenTSDBTest(t)

	resp := &AggregatorsResponse{}

	parser := resp.getCustomParser(client.logger)

	err := parser([]byte(`["sum","avg"]`))

	require.NoError(t, err)
	assert.Equal(t, []string{"sum", "avg"}, resp.Aggregators)
}

// setOpenTSDBTest initializes an Client for testing.
func setOpenTSDBTest(t *testing.T) (*Client, *MockhttpClient) {
	t.Helper()

	opentsdbCfg := Config{
		Host:             "localhost:4242",
		MaxContentLength: 4096,
		MaxPutPointsNum:  1000,
		DetectDeltaNum:   10,
	}

	tsdbClient := New(opentsdbCfg)

	tracer := otel.GetTracerProvider().Tracer("gofr-opentsdb")

	tsdbClient.UseTracer(tracer)

	mocklogger := NewMockLogger(gomock.NewController(t))

	tsdbClient.UseLogger(mocklogger)

	mocklogger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()
	mocklogger.EXPECT().Debug(gomock.Any()).AnyTimes()
	mocklogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
	mocklogger.EXPECT().Log(gomock.Any()).AnyTimes()

	tsdbClient.config.Host = strings.TrimSpace(tsdbClient.config.Host)
	if tsdbClient.config.Host == "" {
		tsdbClient.logger.Errorf("the OpentsdbEndpoint in the given configuration cannot be empty.")
	}

	mockhttp := NewMockhttpClient(gomock.NewController(t))

	tsdbClient.client = mockhttp

	// Set default values for optional configuration fields.
	if tsdbClient.config.MaxPutPointsNum <= 0 {
		tsdbClient.config.MaxPutPointsNum = defaultMaxPutPointsNum
	}

	if tsdbClient.config.DetectDeltaNum <= 0 {
		tsdbClient.config.DetectDeltaNum = defaultDetectDeltaNum
	}

	if tsdbClient.config.MaxContentLength <= 0 {
		tsdbClient.config.MaxContentLength = defaultMaxContentLength
	}

	// Initialize the OpenTSDB client with the given configuration.
	tsdbClient.endpoint = fmt.Sprintf("http://%s", tsdbClient.config.Host)

	return tsdbClient, mockhttp
}

func TestPutSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	PutDataPointNum := 4
	name := []string{"cpu", "disk", "net", "mem"}
	cpuDatas := make([]DataPoint, 0)

	tags := map[string]string{
		"host":      "gofr-host",
		"try-name":  "gofr-sample",
		"demo-name": "opentsdb-test",
	}

	for i := 0; i < PutDataPointNum; i++ {
		val, _ := rand.Int(rand.Reader, big.NewInt(100))
		data := DataPoint{
			Metric:    name[i%len(name)],
			Timestamp: time.Now().Unix(),
			Value:     val.Int64(),
			Tags:      tags,
		}
		cpuDatas = append(cpuDatas, data)
	}

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"StatusCode":200,"failed":0,"success":4}`)),
		}, nil).Times(1)

	resp := &PutResponse{}

	err := client.PutDataPoints(context.Background(), cpuDatas, "details", resp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, int64(len(cpuDatas)), resp.Success)
}

func TestPutInvalidDataPoint(t *testing.T) {
	client, _ := setOpenTSDBTest(t)

	dataPoints := []DataPoint{
		{
			Metric:    "",
			Timestamp: 0,
			Value:     0,
			Tags:      map[string]string{},
		},
	}

	resp := &PutResponse{}

	err := client.PutDataPoints(context.Background(), dataPoints, "", resp)
	require.ErrorIs(t, err, errInvalidDataPoint)
	require.ErrorContains(t, err, "please give a valid value")
}

func TestPutInvalidQueryParam(t *testing.T) {
	client, _ := setOpenTSDBTest(t)

	dataPoints := []DataPoint{
		{
			Metric:    "metric1",
			Timestamp: time.Now().Unix(),
			Value:     100,
			Tags:      map[string]string{"tag1": "value1"},
		},
	}

	resp := &PutResponse{}

	err := client.PutDataPoints(context.Background(), dataPoints, "invalid_param", resp)
	require.ErrorIs(t, err, errInvalidQueryParam)
}

func TestPutErrorResponse(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	dataPoints := []DataPoint{
		{
			Metric:    "invalid_metric_name#$%",
			Timestamp: time.Now().Unix(),
			Value:     100,
			Tags:      map[string]string{"tag1": "value1"},
		},
	}

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader(`{"StatusCode":400,"error":"Invalid metric name"}`)),
		}, nil).Times(1)

	resp := &PutResponse{}

	err := client.PutDataPoints(context.Background(), dataPoints, "", resp)
	require.ErrorIs(t, err, errResp)
	require.ErrorContains(t, err, "status code: 400")
}

func TestPutDataPoints_ServerErrorStatus(t *testing.T) {
	for _, code := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)

			mockHTTP.EXPECT().
				Do(gomock.Any()).
				Return(&http.Response{
					StatusCode: code,
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":500,"message":"Unable to write to HBase"}}`)),
				}, nil).Times(1)

			dataPoints := []DataPoint{{Metric: "cpu", Timestamp: time.Now().Unix(), Value: 1, Tags: map[string]string{"h": "a"}}}
			resp := &PutResponse{}

			err := client.PutDataPoints(context.Background(), dataPoints, "", resp)

			require.ErrorIs(t, err, errResp)
			require.ErrorContains(t, err, fmt.Sprintf("status code: %d", code))
			require.Equal(t, &PutResponse{}, resp)
		})
	}
}

func TestPostQuerySuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	st1 := time.Now().Unix() - 3600
	st2 := time.Now().Unix()
	queryParam := QueryParam{
		Start: st1,
		End:   st2,
	}

	name := []string{"cpu", "disk", "net", "mem"}
	subqueries := make([]SubQuery, 0, len(name))
	tags := map[string]string{
		"host":      "gofr-host",
		"try-name":  "gofr-sample",
		"demo-name": "opentsdb-test",
	}

	for _, metric := range name {
		subQuery := SubQuery{
			Aggregator: "sum",
			Metric:     metric,
			Tags:       tags,
		}
		subqueries = append(subqueries, subQuery)
	}

	queryParam.Queries = subqueries

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(`[{"metric":"net","timestamp":1728836485000,"value":` +
				`"19.499737232159088","tags":{"demo-name":"opentsdb-test","host":"gofr-host","try-name":` +
				`"gofr-sample"},"tsuid":"000003000001000001000002000007000003000008"},{"metric":"disk",` +
				`"timestamp":1728836485000,"value":"98.53097270356102","tags":{"demo-name":"opentsdb-test",` +
				`"host":"gofr-host","try-name":"gofr-sample"},"tsuid":"000002000001000001000002000007000003000008"}` +
				`,{"metric":"cpu","timestamp":1728836485000,"value":"49.47446557839882","tags":{"demo-name":"opentsdb` +
				`-test","host":"gofr-host","try-name":"gofr-sample"},"tsuid":"000001000001000001000002000007000003000008"}` +
				`,{"metric":"mem","timestamp":1728836485000,"value":"28.62340008609452","tags":{"demo-name":"opentsdb-test",` +
				`"host":"gofr-host","try-name":"gofr-sample"},"tsuid":"000004000001000001000002000007000003000008"}]`)),
		}, nil).Times(1)

	queryResp := &QueryResponse{}
	err := client.QueryDataPoints(context.Background(), &queryParam, queryResp)
	require.NoError(t, err)
	require.NotNil(t, queryResp)

	require.Len(t, queryResp.QueryRespCnts, 4)
}

func TestPostQueryLastSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	name := []string{"cpu", "disk", "net", "mem"}
	subqueriesLast := make([]SubQueryLast, 0, len(name))
	tags := map[string]string{
		"host":      "gofr-host",
		"try-name":  "gofr-sample",
		"demo-name": "opentsdb-test",
	}

	for _, metric := range name {
		subQueryLast := SubQueryLast{
			Metric: metric,
			Tags:   tags,
		}
		subqueriesLast = append(subqueriesLast, subQueryLast)
	}

	queryLastParam := QueryLastParam{
		Queries:      subqueriesLast,
		ResolveNames: true,
		BackScan:     24,
	}

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(`[{"metric":"net","timestamp":1728836485000,"value":` +
				`"19.499737232159088","tags":{"demo-name":"opentsdb-test","host":"gofr-host","try-name":` +
				`"gofr-sample"},"tsuid":"000003000001000001000002000007000003000008"},{"metric":"disk",` +
				`"timestamp":1728836485000,"value":"98.53097270356102","tags":{"demo-name":"opentsdb-test",` +
				`"host":"gofr-host","try-name":"gofr-sample"},"tsuid":"000002000001000001000002000007000003000008"}` +
				`,{"metric":"cpu","timestamp":1728836485000,"value":"49.47446557839882","tags":{"demo-name":"opentsdb` +
				`-test","host":"gofr-host","try-name":"gofr-sample"},"tsuid":"000001000001000001000002000007000003000008"}` +
				`,{"metric":"mem","timestamp":1728836485000,"value":"28.62340008609452","tags":{"demo-name":"opentsdb-test",` +
				`"host":"gofr-host","try-name":"gofr-sample"},"tsuid":"000004000001000001000002000007000003000008"}]`)),
		}, nil).Times(1)

	queryLastResp := &QueryLastResponse{}

	err := client.QueryLatestDataPoints(context.Background(), &queryLastParam, queryLastResp)
	require.NoError(t, err)
	require.NotNil(t, queryLastResp)

	require.Len(t, queryLastResp.QueryRespCnts, 4)
}

func TestPostQueryDeleteSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	st1 := time.Now().Unix() - 3600
	st2 := time.Now().Unix()
	queryParam := QueryParam{
		Start:  st1,
		End:    st2,
		Delete: true,
	}

	name := []string{"cpu", "disk", "net", "mem"}
	subqueries := make([]SubQuery, 0, len(name))
	tags := map[string]string{
		"host":      "gofr-host",
		"try-name":  "gofr-sample",
		"demo-name": "opentsdb-test",
	}

	for _, metric := range name {
		subQuery := SubQuery{
			Aggregator: "sum",
			Metric:     metric,
			Tags:       tags,
		}
		subqueries = append(subqueries, subQuery)
	}

	queryParam.Queries = subqueries

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`[]`)),
		}, nil).Times(1)

	deleteResp := &QueryResponse{}

	err := client.QueryDataPoints(context.Background(), &queryParam, deleteResp)
	require.NoError(t, err)
	require.NotNil(t, deleteResp)
}

func TestGetAggregatorsSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	expectedResponse := `["sum","avg","max","min","count"]`

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(expectedResponse)), // Response body with aggregators
		}, nil).Times(1)

	aggreResp := &AggregatorsResponse{}

	err := client.GetAggregators(context.Background(), aggreResp)
	require.NoError(t, err)
	require.NotNil(t, aggreResp)

	var aggregators []string

	err = json.Unmarshal([]byte(expectedResponse), &aggregators)
	require.NoError(t, err)
	require.ElementsMatch(t, aggregators, aggreResp.Aggregators) // Assuming your response has an Aggregators field
}

func TestGetVersionSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	expectedResponse := `{"short_revision":"","repo":"/opt/opentsdb/opentsdb-2.4.0/build",` +
		`"host":"a0d1ce2d1fd7","version":"2.4.0","full_revision":"","repo_status":"MODIFIED"` +
		`,"user":"root","branch":"","timestamp":"1607178614"}`

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(expectedResponse)), // Response body for version
		}, nil).Times(1)

	versionResp := &VersionResponse{}

	err := client.version(context.Background(), versionResp)
	require.NoError(t, err)
	require.NotNil(t, versionResp)

	var versionData struct {
		Version string `json:"version"`
	}

	err = json.Unmarshal([]byte(expectedResponse), &versionData)
	require.NoError(t, err)

	require.Equal(t, versionData.Version, versionResp.VersionInfo["version"])
}

func TestUpdateAnnotationSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	custom := map[string]string{
		"owner": "gofr",
		"host":  "gofr-host",
	}
	addedST := time.Now().Unix()
	addedTsuid := "000001000001000002"
	anno := Annotation{
		StartTime:   addedST,
		TSUID:       addedTsuid,
		Description: "gofrf test annotation",
		Notes:       "These would be details about the event, the description is just a summary",
		Custom:      custom,
	}

	expectedResponse := `{"tsuid":"000001000001000002","description":"gofrf test annotation","notes":` +
		`"These would be details about the event, the description is just a summary","custom":{"host":` +
		`"gofr-host","owner":"gofr"},"startTime":` + fmt.Sprintf("%d", addedST) + `,"endTime":0}`

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(expectedResponse)), // Response body for the annotation
		}, nil).Times(1)

	queryAnnoResp := &AnnotationResponse{}

	err := client.PostAnnotation(context.Background(), &anno, queryAnnoResp)

	require.NoError(t, err)
	require.NotNil(t, queryAnnoResp)

	require.Equal(t, anno.TSUID, queryAnnoResp.TSUID)
	require.Equal(t, anno.StartTime, queryAnnoResp.StartTime)
	require.Equal(t, anno.Description, queryAnnoResp.Description)
	require.Equal(t, anno.Notes, queryAnnoResp.Notes)
	require.Equal(t, anno.Custom, queryAnnoResp.Custom)
}

func TestQueryAnnotationSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	custom := map[string]string{
		"owner": "gofr",
		"host":  "gofr-host",
	}
	addedST := time.Now().Unix()
	addedTsuid := "000001000001000002"
	anno := Annotation{
		StartTime:   addedST,
		TSUID:       addedTsuid,
		Description: "gofr test annotation",
		Notes:       "These would be details about the event, the description is just a summary",
		Custom:      custom,
	}

	mockResponse := `{"tsuid":"000001000001000002","description":"gofr test annotation","notes":"These` +
		` would be details about the event, the description is just a summary","custom":{"host"` +
		`:"gofr-host","owner":"gofr"},"startTime":1728841614,"endTime":0}`

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(mockResponse)), // Fresh body each time
			}, nil
		}).Times(2)

	postResp := &AnnotationResponse{}

	err := client.PostAnnotation(context.Background(), &anno, postResp)
	require.NoError(t, err)
	require.NotNil(t, postResp)

	queryAnnoMap := map[string]any{
		anQueryStartTime: addedST,
		anQueryTSUid:     addedTsuid,
	}

	queryResp := &AnnotationResponse{}

	err = client.QueryAnnotation(context.Background(), queryAnnoMap, queryResp)
	require.NoError(t, err)
	require.NotNil(t, queryResp)
}

func TestDeleteAnnotationSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	custom := map[string]string{
		"owner": "gofr",
		"host":  "gofr-host",
	}
	addedST := time.Now().Unix()
	addedTsuid := "000001000001000002"
	anno := Annotation{
		StartTime:   addedST,
		TSUID:       addedTsuid,
		Description: "gofr-host test annotation",
		Notes:       "These would be details about the event, the description is just a summary",
		Custom:      custom,
	}

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(`{
				"tsuid": "000001000001000002",
				"description": "gofr-host test annotation",
				"notes": "These would be details about the event, the description is just a summary",
				"custom": {"host": "gofr-host", "owner": "gofr"},
				"startTime": 1728843749,
				"endTime": 0
			}`)),
		}, nil).Times(1)

	postResp := &AnnotationResponse{}

	err := client.PostAnnotation(context.Background(), &anno, postResp)
	require.NoError(t, err)
	require.NotNil(t, postResp)

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusNoContent,
			Body:       http.NoBody,
		}, nil).Times(1)

	deleteResp := &AnnotationResponse{}

	err = client.DeleteAnnotation(context.Background(), &anno, deleteResp)
	require.NoError(t, err)
	require.NotNil(t, deleteResp)

	require.Empty(t, deleteResp.TSUID)
	require.Empty(t, deleteResp.StartTime)
	require.Empty(t, deleteResp.Description)
}

func TestVersionSpanParent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"version":"2.9.0"}`)
	}))
	defer server.Close()

	recorder := tracetest.NewSpanRecorder()

	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { require.NoError(t, tp.Shutdown(t.Context())) }()

	client := New(Config{Host: strings.TrimPrefix(server.URL, "http://")})
	logger := NewMockLogger(gomock.NewController(t))
	logger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
	logger.EXPECT().Logf(gomock.Any(), gomock.Any()).AnyTimes()
	logger.EXPECT().Debug(gomock.Any()).AnyTimes()
	logger.EXPECT().Log(gomock.Any()).AnyTimes()
	client.UseLogger(logger)
	client.UseTracer(tp.Tracer("test"))

	client.Connect()
	checkVersionParent(t, recorder.Ended(), "opentsdb-Connect")

	recorder.Reset()

	ctx, caller := tp.Tracer("test").Start(t.Context(), "caller")
	defer caller.End()

	_, err := client.HealthCheck(ctx)
	require.NoError(t, err)
	checkVersionParent(t, recorder.Ended(), "opentsdb-HealthCheck")
	require.Equal(t, caller.SpanContext(), recorder.Ended()[1].Parent())
}

func checkVersionParent(t *testing.T, spans []sdktrace.ReadOnlySpan, operation string) {
	t.Helper()
	require.Len(t, spans, 2)
	require.Equal(t, "opentsdb-Version", spans[0].Name())
	require.Equal(t, operation, spans[1].Name())
	require.Equal(t, spans[1].SpanContext(), spans[0].Parent())
}

func TestHealthCheck_Success(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"version": "2.9.0"}`)),
		}, nil).
		Times(1)

	mockConn := NewMockconnection(gomock.NewController(t))

	mockConn.EXPECT().Close()

	origDial := dialContext

	t.Cleanup(func() { dialContext = origDial })

	dialContext = func(context.Context, string, string) (net.Conn, error) {
		return mockConn, nil
	}

	resp, err := client.HealthCheck(context.Background())

	require.NoError(t, err, "Expected no error during health check")
	require.NotNil(t, resp, "Expected response to be not nil")
	require.Equal(t, "UP", resp.(*Health).Status, "Expected status to be UP")
	require.Equal(t, "2.9.0", resp.(*Health).Details["version"], "Expected version to be 2.9.0")
}

func TestHealthCheck_ServerErrorStatus(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":503,"message":"down"}}`)),
		}, nil).
		Times(1)

	mockConn := NewMockconnection(gomock.NewController(t))

	mockConn.EXPECT().Close()

	origDial := dialContext

	t.Cleanup(func() { dialContext = origDial })

	dialContext = func(context.Context, string, string) (net.Conn, error) {
		return mockConn, nil
	}

	resp, err := client.HealthCheck(context.Background())

	require.ErrorIs(t, err, errResp)
	require.Nil(t, resp)
}

func TestHealthCheck_Failure(t *testing.T) {
	client, _ := setOpenTSDBTest(t)

	origDial := dialContext

	t.Cleanup(func() { dialContext = origDial })

	dialContext = func(context.Context, string, string) (net.Conn, error) {
		return nil, errConnection
	}

	resp, err := client.HealthCheck(context.Background())

	require.Nil(t, resp, "Expected response to be nil")
	require.EqualError(t, err, "connection error", "Expected error during health check")
}

func TestHealthCheck_ContextCanceled(t *testing.T) {
	client, _ := setOpenTSDBTest(t)

	// A listener that accepts connections, so only the canceled context can fail the dial. The
	// mock HTTP client has no expectations: reaching the version request fails the test.
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = ln.Close() })

	client.config.Host = ln.Addr().String()

	origDial := dialContext

	t.Cleanup(func() { dialContext = origDial })

	dialContext = (&net.Dialer{}).DialContext

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	resp, err := client.HealthCheck(ctx)

	require.Nil(t, resp)
	require.ErrorIs(t, err, context.Canceled)
}

func TestConnect(t *testing.T) {
	tests := []struct {
		desc       string
		body       string
		tracer     any
		setupMocks func(l *MockLogger)
	}{
		{
			desc:   "version fetched successfully",
			body:   `{"version":"2.4.0"}`,
			tracer: otel.GetTracerProvider().Tracer("gofr-opentsdb"),
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Logf("connected to OpenTSDB at %s", gomock.Any()).Times(1)
			},
		},
		{
			desc: "version request fails to parse",
			body: `not-json`,
			setupMocks: func(l *MockLogger) {
				l.EXPECT().Errorf("unmarshal %s error: %s", gomock.Any(), gomock.Any()).Times(1)
				l.EXPECT().Errorf("error while connecting to OpenTSDB: %v", gomock.Any()).Times(1)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			host := server.Listener.Addr().String()

			mockLogger := NewMockLogger(gomock.NewController(t))
			mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()
			mockLogger.EXPECT().Debugf(gomock.Any(), gomock.Any()).AnyTimes()
			tc.setupMocks(mockLogger)

			client := New(Config{Host: host})
			client.UseLogger(mockLogger)
			client.UseTracer(tc.tracer)

			client.Connect()

			assert.Equal(t, "http://"+host, client.endpoint)
			assert.Equal(t, defaultMaxPutPointsNum, client.config.MaxPutPointsNum)
		})
	}
}

func TestPutDataPoints_Errors(t *testing.T) {
	validPoints := []DataPoint{{Metric: "cpu", Timestamp: 1, Value: 1, Tags: map[string]string{"host": "h"}}}

	tests := []struct {
		desc     string
		datas    any
		resp     any
		param    string
		mockCall func(m *MockhttpClient)
		expErr   error
	}{
		{
			desc:     "invalid response type",
			datas:    validPoints,
			resp:     &QueryResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidResponseType,
		},
		{
			desc:     "invalid datapoints type",
			datas:    "not-datapoints",
			resp:     &PutResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidParam,
		},
		{
			desc:     "empty datapoints",
			datas:    []DataPoint{},
			resp:     &PutResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidDataPoint,
		},
		{
			desc:  "http request failure",
			datas: validPoints,
			resp:  &PutResponse{},
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed)
			},
			expErr: errRequestFailed,
		},
		{
			desc:  "response contains put errors",
			datas: validPoints,
			resp:  &PutResponse{},
			param: "summary",
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(&http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(
						`{"failed":1,"success":0,"errors":[{"datapoint":{"metric":"cpu"},"error":"bad"}]}`)),
				}, nil)
			},
			expErr: errUnexpected,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)
			tc.mockCall(mockHTTP)

			err := client.PutDataPoints(t.Context(), tc.datas, tc.param, tc.resp)

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

func TestQueryDataPoints_Errors(t *testing.T) {
	validQuery := []SubQuery{{Aggregator: "sum", Metric: "cpu"}}

	tests := []struct {
		desc      string
		param     any
		resp      any
		mockCall  func(m *MockhttpClient)
		expErrMsg string
		expErr    error
	}{
		{
			desc:      "invalid param type",
			param:     QueryParam{},
			resp:      &QueryResponse{},
			mockCall:  func(*MockhttpClient) {},
			expErrMsg: "Must be *QueryParam",
			expErr:    errInvalidParam,
		},
		{
			desc:      "invalid response type",
			param:     &QueryParam{},
			resp:      &PutResponse{},
			mockCall:  func(*MockhttpClient) {},
			expErrMsg: "Must be *QueryResponse",
			expErr:    errInvalidResponseType,
		},
		{
			desc:      "invalid query params",
			param:     &QueryParam{Start: 1},
			resp:      &QueryResponse{},
			mockCall:  func(*MockhttpClient) {},
			expErrMsg: errInvalidQueryParam.Error(),
			expErr:    errInvalidQueryParam,
		},
		{
			desc: "query body marshal failure",
			param: &QueryParam{Start: 1, Queries: []SubQuery{{
				Aggregator: "sum", Metric: "cpu", RateParams: map[string]any{queryRateOptionCounter: make(chan int)},
			}}},
			resp:      &QueryResponse{},
			mockCall:  func(*MockhttpClient) {},
			expErrMsg: "failed to marshal query param",
		},
		{
			desc:  "http request failure",
			param: &QueryParam{Start: 1, Queries: validQuery},
			resp:  &QueryResponse{},
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed)
			},
			expErrMsg: errRequestFailed.Error(),
		},
		{
			desc:  "service unavailable with JSON object body",
			param: &QueryParam{Start: 1, Queries: validQuery},
			resp:  &QueryResponse{},
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(&http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":503,"message":"down"}}`)),
				}, nil)
			},
			expErrMsg: "status code: 503",
			expErr:    errResp,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)
			tc.mockCall(mockHTTP)

			err := client.QueryDataPoints(t.Context(), tc.param, tc.resp)

			require.ErrorContains(t, err, tc.expErrMsg)
			requireSentinel(t, err, tc.expErr)
		})
	}
}

// requireSentinel asserts errors.Is(err, expErr) for rows that name a sentinel. Rows whose error
// has no sentinel (a wrapped driver or JSON error) leave expErr nil and rely on the message.
func requireSentinel(t *testing.T, err, expErr error) {
	t.Helper()

	if expErr == nil {
		return
	}

	require.ErrorIs(t, err, expErr)
}

func TestQueryLatestDataPoints_Errors(t *testing.T) {
	tests := []struct {
		desc     string
		param    any
		resp     any
		mockCall func(m *MockhttpClient)
		expErr   error
	}{
		{
			desc:     "invalid param type",
			param:    QueryLastParam{},
			resp:     &QueryLastResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidParam,
		},
		{
			desc:     "invalid response type",
			param:    &QueryLastParam{},
			resp:     &QueryResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidResponseType,
		},
		{
			desc:     "invalid query last params",
			param:    &QueryLastParam{Queries: []SubQueryLast{{Metric: ""}}},
			resp:     &QueryLastResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidQueryParam,
		},
		{
			desc:  "http request failure",
			param: &QueryLastParam{Queries: []SubQueryLast{{Metric: "cpu"}}},
			resp:  &QueryLastResponse{},
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed)
			},
			expErr: errRequestFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)
			tc.mockCall(mockHTTP)

			err := client.QueryLatestDataPoints(t.Context(), tc.param, tc.resp)

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

func TestQueryAnnotation_Errors(t *testing.T) {
	tests := []struct {
		desc     string
		param    map[string]any
		resp     any
		mockCall func(m *MockhttpClient)
		expErr   error
	}{
		{
			desc:     "invalid response type",
			param:    map[string]any{anQueryTSUid: "0001"},
			resp:     &QueryResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidResponseType,
		},
		{
			desc:     "empty query params",
			param:    map[string]any{},
			resp:     &AnnotationResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidQueryParam,
		},
		{
			desc:  "http request failure",
			param: map[string]any{anQueryTSUid: "0001"},
			resp:  &AnnotationResponse{},
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed)
			},
			expErr: errRequestFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)
			tc.mockCall(mockHTTP)

			err := client.QueryAnnotation(t.Context(), tc.param, tc.resp)

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

func TestPutAnnotationSuccess(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	anno := Annotation{StartTime: 1728841614, TSUID: "000001000001000002", Description: "updated"}

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, http.MethodPut, req.Method)

			return &http.Response{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(
					`{"tsuid":"000001000001000002","description":"updated","startTime":1728841614}`)),
			}, nil
		}).Times(1)

	resp := &AnnotationResponse{}

	err := client.PutAnnotation(t.Context(), &anno, resp)

	require.NoError(t, err)
	assert.Equal(t, anno.TSUID, resp.TSUID)
	assert.Equal(t, anno.Description, resp.Description)
}

func TestGetAggregators_Errors(t *testing.T) {
	tests := []struct {
		desc     string
		resp     any
		mockCall func(m *MockhttpClient)
		expErr   error
	}{
		{
			desc:     "invalid response type",
			resp:     &QueryResponse{},
			mockCall: func(*MockhttpClient) {},
			expErr:   errInvalidResponseType,
		},
		{
			desc: "http request failure",
			resp: &AggregatorsResponse{},
			mockCall: func(m *MockhttpClient) {
				m.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed)
			},
			expErr: errRequestFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			client, mockHTTP := setOpenTSDBTest(t)
			tc.mockCall(mockHTTP)

			err := client.GetAggregators(t.Context(), tc.resp)

			require.ErrorIs(t, err, tc.expErr)
		})
	}
}

func TestHealthCheck_VersionFailure(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	originalDial := dialContext

	t.Cleanup(func() { dialContext = originalDial })

	mockConn := NewMockconnection(gomock.NewController(t))
	mockConn.EXPECT().Close().Return(nil).Times(1)

	dialContext = func(context.Context, string, string) (net.Conn, error) {
		return mockConn, nil
	}

	mockHTTP.EXPECT().Do(gomock.Any()).Return(nil, errRequestFailed).Times(1)

	resp, err := client.HealthCheck(t.Context())

	require.ErrorIs(t, err, errRequestFailed)
	assert.Nil(t, resp)
}

func TestPutFailedDetailsReachCaller(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(&http.Response{
			StatusCode: http.StatusOK,
			Body: io.NopCloser(strings.NewReader(
				`{"failed":1,"success":1,"errors":[{"datapoint":{"metric":"cpu"},"error":"bad point"}]}`)),
		}, nil).Times(1)

	dataPoints := []DataPoint{
		{Metric: "cpu", Timestamp: time.Now().Unix(), Value: 1, Tags: map[string]string{"h": "a"}},
		{Metric: "mem", Timestamp: time.Now().Unix(), Value: 2, Tags: map[string]string{"h": "a"}},
	}
	resp := &PutResponse{}

	err := client.PutDataPoints(context.Background(), dataPoints, "details", resp)
	require.Error(t, err)
	require.Equal(t, int64(1), resp.Failed)
	require.Equal(t, int64(1), resp.Success)
	require.Len(t, resp.Errors, 1)
}

func TestPutBatchesByMaxPutPointsNum(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)
	client.config.MaxPutPointsNum = 2

	// Build each reply in DoAndReturn so every call gets a fresh Body, and
	// answer with the number of points that batch actually carried.
	mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)

			var batch []DataPoint
			require.NoError(t, json.Unmarshal(body, &batch))

			return &http.Response{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(
					fmt.Sprintf(`{"failed":0,"success":%d}`, len(batch)))),
			}, nil
		}).Times(3)

	dataPoints := make([]DataPoint, 0, 5)
	for i := range 5 {
		dataPoints = append(dataPoints, DataPoint{
			Metric: "cpu", Timestamp: time.Now().Unix() + int64(i), Value: i,
			Tags: map[string]string{"h": "a"},
		})
	}

	resp := &PutResponse{}
	err := client.PutDataPoints(context.Background(), dataPoints, "summary", resp)
	require.NoError(t, err)
	require.Equal(t, int64(5), resp.Success)
}

func TestPutBadFirstBatchStillSendsSecond(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)
	client.config.MaxPutPointsNum = 2

	calls := 0

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		DoAndReturn(func(*http.Request) (*http.Response, error) {
			calls++

			if calls == 1 {
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Body: io.NopCloser(strings.NewReader(
						`{"failed":1,"success":1,"errors":[{"datapoint":{"metric":"cpu"},"error":"bad point"}]}`)),
				}, nil
			}

			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"failed":0,"success":2}`)),
			}, nil
		}).Times(2)

	dataPoints := make([]DataPoint, 0, 4)
	for i := range 4 {
		dataPoints = append(dataPoints, DataPoint{
			Metric: "cpu", Timestamp: time.Now().Unix() + int64(i), Value: i,
			Tags: map[string]string{"h": "a"},
		})
	}

	resp := &PutResponse{}
	err := client.PutDataPoints(context.Background(), dataPoints, "details", resp)

	require.Error(t, err)
	require.Equal(t, 2, calls)
	require.Equal(t, int64(3), resp.Success)
	require.Equal(t, int64(1), resp.Failed)
	require.Len(t, resp.Errors, 1)
}

func TestPutStopsEarlyWhenServerUnreachable(t *testing.T) {
	client, mockHTTP := setOpenTSDBTest(t)
	client.config.MaxPutPointsNum = 2

	mockHTTP.EXPECT().
		Do(gomock.Any()).
		Return(nil, &url.Error{Op: "Post", URL: "http://localhost:4242/api/put", Err: errConnection}).
		Times(1)

	dataPoints := make([]DataPoint, 0, 4)
	for i := range 4 {
		dataPoints = append(dataPoints, DataPoint{
			Metric: "cpu", Timestamp: time.Now().Unix() + int64(i), Value: i,
			Tags: map[string]string{"h": "a"},
		})
	}

	resp := &PutResponse{}
	err := client.PutDataPoints(context.Background(), dataPoints, "summary", resp)

	require.ErrorIs(t, err, errConnection)
	require.Equal(t, int64(0), resp.Success)
}
