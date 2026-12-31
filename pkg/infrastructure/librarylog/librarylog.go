// Package librarylog sends what the libraries print to standard error by themselves to the proxy's own log. Such
// a line may quote anything the library was given, so it is an attribute, which the log encrypts, and no message.
package librarylog

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	azurelog "github.com/Azure/azure-sdk-for-go/sdk/azcore/log"
	"github.com/aws/smithy-go/logging"
	"github.com/go-logr/logr/funcr"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc/grpclog"
)

var current atomic.Pointer[slog.Logger]

// SendTo makes logger the log that the libraries' lines go to. It is called after slog.SetDefault, which would
// write the lines of the standard library's log (net/http's: a panic of a handler, ...) as messages.
func SendTo(logger *slog.Logger) {
	current.Store(logger)
	log.SetFlags(0)
	log.SetPrefix("")
	log.SetOutput(library("go"))
	replaceOnce()
}

var replaceOnce = sync.OnceFunc(func() {
	redis.SetLogger(redisLog{})
	_ = mysql.SetLogger(mysqlLog{}) // it fails for nil only
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { library("opentelemetry").failed(err) }))
	otel.SetLogger(funcr.New(func(prefix, args string) { library("opentelemetry").log(prefix + " " + args) }, funcr.Options{}))
	grpclog.SetLoggerV2(grpclog.NewLoggerV2(io.Discard, io.Discard, library("grpc")))
	if os.Getenv("AZURE_SDK_GO_LOGGING") == "all" {
		// its own switch to print to standard error
		azurelog.SetListener(func(event azurelog.Event, text string) { library("azure").log(string(event) + ": " + text) })
	}
})

// library is the name of a library that logs.
type library string

func (l library) log(text string) {
	logger().Warn("a library reports", "library", string(l), "text", strings.TrimSpace(text))
}

// failed logs an error the library met on a connection of its own, of which the log says where and with which code.
func (l library) failed(err error) {
	logger().Warn("a library failed", "library", string(l), "error", err)
}

func logger() *slog.Logger {
	if logger := current.Load(); logger != nil {
		return logger
	}
	return slog.Default()
}

// Write logs one line of the library.
func (l library) Write(b []byte) (int, error) {
	l.log(string(b))
	return len(b), nil
}

type redisLog struct{}

func (redisLog) Printf(_ context.Context, format string, v ...any) {
	library("redis").log(fmt.Sprintf(format, v...))
}

type mysqlLog struct{}

func (mysqlLog) Print(v ...any) { library("mysql").log(fmt.Sprint(v...)) }

// AWS is the log of the AWS SDK's clients.
var AWS = logging.LoggerFunc(func(_ logging.Classification, format string, v ...any) {
	library("aws").log(fmt.Sprintf(format, v...))
})
