//! One log line per call (docs/sidecar.md §8, Logs).
//!
//! [`LogLayer`] logs each call's method path, its duration and its gRPC code,
//! and nothing else: never a request or response body, a metadata value, a
//! filesystem path, a status message or a credential. The code comes from the
//! response's headers when the call failed before answering, and from its
//! trailers otherwise, so the line is written once the response body is done.

use std::future::Future;
use std::pin::Pin;
use std::task::{Context, Poll};
use std::time::Instant;

use http_body::{Body, Frame, SizeHint};
use tonic::Code;
use tower::{Layer, Service};

/// Wraps a service in [`LogCalls`].
#[derive(Debug, Clone, Copy, Default)]
pub struct LogLayer;

impl<S> Layer<S> for LogLayer {
    type Service = LogCalls<S>;

    fn layer(&self, inner: S) -> Self::Service {
        LogCalls { inner }
    }
}

/// A service that logs each call's method, duration and gRPC code.
#[derive(Debug, Clone)]
pub struct LogCalls<S> {
    inner: S,
}

type BoxFuture<T> = Pin<Box<dyn Future<Output = T> + Send>>;

impl<S, ReqBody, ResBody> Service<http::Request<ReqBody>> for LogCalls<S>
where
    S: Service<http::Request<ReqBody>, Response = http::Response<ResBody>>,
    S::Future: Send + 'static,
{
    type Response = http::Response<LoggedBody<ResBody>>;
    type Error = S::Error;
    type Future = BoxFuture<Result<Self::Response, Self::Error>>;

    fn poll_ready(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), Self::Error>> {
        self.inner.poll_ready(cx)
    }

    fn call(&mut self, request: http::Request<ReqBody>) -> Self::Future {
        let mut record = CallRecord {
            method: request.uri().path().to_owned(),
            started: Instant::now(),
            code: None,
            logged: false,
        };
        let future = self.inner.call(request);
        Box::pin(async move {
            match future.await {
                Ok(response) => {
                    record.code = grpc_code(response.headers());
                    Ok(response.map(|inner| LoggedBody { inner, record }))
                }
                Err(error) => {
                    // The service failed rather than answering: the client
                    // sees no grpc-status, which gRPC reads as UNKNOWN.
                    record.log(Code::Unknown, Some("the service failed before answering"));
                    Err(error)
                }
            }
        })
    }
}

pin_project_lite::pin_project! {
    /// A response body that writes its call's log line when it is done.
    pub struct LoggedBody<B> {
        #[pin]
        inner: B,
        record: CallRecord,
    }
}

impl<B: Body> Body for LoggedBody<B> {
    type Data = B::Data;
    type Error = B::Error;

    fn poll_frame(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
    ) -> Poll<Option<Result<Frame<Self::Data>, Self::Error>>> {
        let this = self.project();
        let polled = this.inner.poll_frame(cx);
        match &polled {
            Poll::Ready(Some(Ok(frame))) => {
                if let Some(code) = frame.trailers_ref().and_then(grpc_code) {
                    this.record.code = Some(code);
                }
            }
            Poll::Ready(None) => this.record.finish(),
            Poll::Ready(Some(Err(_))) | Poll::Pending => {}
        }
        polled
    }

    fn is_end_stream(&self) -> bool {
        self.inner.is_end_stream()
    }

    fn size_hint(&self) -> SizeHint {
        self.inner.size_hint()
    }
}

/// What is known about one call. It logs once: when the body ends, or, for a
/// body that is dropped before it ends, when it is dropped.
struct CallRecord {
    method: String,
    started: Instant,
    code: Option<Code>,
    logged: bool,
}

impl CallRecord {
    fn finish(&mut self) {
        // gRPC reads a response without a grpc-status as UNKNOWN.
        let code = self.code.unwrap_or(Code::Unknown);
        self.log(code, None);
    }

    fn log(&mut self, code: Code, note: Option<&str>) {
        if self.logged {
            return;
        }
        self.logged = true;
        let duration_ms = self.started.elapsed().as_secs_f64() * 1000.0;
        let code = code_name(code);
        match note {
            Some(note) => tracing::info!(method = %self.method, duration_ms, code, note, "call"),
            None => tracing::info!(method = %self.method, duration_ms, code, "call"),
        }
    }
}

impl Drop for CallRecord {
    fn drop(&mut self) {
        if self.code.is_some() {
            self.finish();
        } else {
            // The body was dropped before its trailers: the client went away,
            // or the response stream failed.
            self.log(Code::Cancelled, Some("the response ended early"));
        }
    }
}

fn grpc_code(headers: &http::HeaderMap) -> Option<Code> {
    headers
        .get("grpc-status")
        .map(|value| Code::from_bytes(value.as_bytes()))
}

fn code_name(code: Code) -> &'static str {
    match code {
        Code::Ok => "OK",
        Code::Cancelled => "CANCELLED",
        Code::Unknown => "UNKNOWN",
        Code::InvalidArgument => "INVALID_ARGUMENT",
        Code::DeadlineExceeded => "DEADLINE_EXCEEDED",
        Code::NotFound => "NOT_FOUND",
        Code::AlreadyExists => "ALREADY_EXISTS",
        Code::PermissionDenied => "PERMISSION_DENIED",
        Code::ResourceExhausted => "RESOURCE_EXHAUSTED",
        Code::FailedPrecondition => "FAILED_PRECONDITION",
        Code::Aborted => "ABORTED",
        Code::OutOfRange => "OUT_OF_RANGE",
        Code::Unimplemented => "UNIMPLEMENTED",
        Code::Internal => "INTERNAL",
        Code::Unavailable => "UNAVAILABLE",
        Code::DataLoss => "DATA_LOSS",
        Code::Unauthenticated => "UNAUTHENTICATED",
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::convert::Infallible;
    use std::io::Write;
    use std::sync::{Arc, Mutex};

    use http_body_util::{BodyExt, Full, StreamBody};
    use tonic::codegen::Bytes;
    use tower::ServiceExt;

    /// Collects what a tracing subscriber writes.
    #[derive(Clone, Default)]
    struct Captured(Arc<Mutex<Vec<u8>>>);

    impl Write for Captured {
        fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
            self.0.lock().unwrap().extend_from_slice(buf);
            Ok(buf.len())
        }

        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    impl Captured {
        fn text(&self) -> String {
            String::from_utf8(self.0.lock().unwrap().clone()).unwrap()
        }
    }

    fn subscriber(captured: &Captured) -> impl tracing::Subscriber {
        let captured = captured.clone();
        tracing_subscriber::fmt()
            .with_writer(move || captured.clone())
            .with_ansi(false)
            .finish()
    }

    const SECRET_BODY: &str = "/home/someone/secret/path";
    const SECRET_HEADER: &str = "Bearer not-for-the-logs";

    fn request() -> http::Request<String> {
        http::Request::builder()
            .uri("/atomic.ViewService/ListViews")
            .header("authorization", SECRET_HEADER)
            .body(SECRET_BODY.to_owned())
            .unwrap()
    }

    async fn drain<B: Body>(body: B)
    where
        B::Error: std::fmt::Debug,
    {
        body.collect().await.unwrap();
    }

    #[tokio::test]
    async fn logs_the_method_and_the_code_from_the_trailers() {
        let captured = Captured::default();
        let _guard = tracing::subscriber::set_default(subscriber(&captured));

        let service = tower::service_fn(|_: http::Request<String>| async {
            let mut trailers = http::HeaderMap::new();
            trailers.insert("grpc-status", "13".parse().unwrap());
            trailers.insert("grpc-message", SECRET_BODY.parse().unwrap());
            let frames = vec![
                Ok::<_, Infallible>(Frame::data(Bytes::from(SECRET_BODY))),
                Ok(Frame::trailers(trailers)),
            ];
            let body = StreamBody::new(futures_util::stream::iter(frames));
            Ok::<_, Infallible>(http::Response::new(body))
        });
        let response = LogLayer.layer(service).oneshot(request()).await.unwrap();
        drain(response.into_body()).await;

        let text = captured.text();
        assert!(
            text.contains("method=/atomic.ViewService/ListViews"),
            "{text}"
        );
        assert!(text.contains("code=\"INTERNAL\""), "{text}");
        assert!(text.contains("duration_ms="), "{text}");
        assert!(!text.contains(SECRET_BODY), "{text}");
        assert!(!text.contains(SECRET_HEADER), "{text}");
        assert_eq!(text.lines().count(), 1, "{text}");
    }

    #[tokio::test]
    async fn logs_the_code_from_the_headers_of_a_trailers_only_response() {
        let captured = Captured::default();
        let _guard = tracing::subscriber::set_default(subscriber(&captured));

        let service = tower::service_fn(|_: http::Request<String>| async {
            let response = tonic::Status::permission_denied(SECRET_BODY).into_http();
            Ok::<_, Infallible>(response)
        });
        let response = LogLayer.layer(service).oneshot(request()).await.unwrap();
        drain(response.into_body()).await;

        let text = captured.text();
        assert!(text.contains("code=\"PERMISSION_DENIED\""), "{text}");
        assert!(!text.contains(SECRET_BODY), "{text}");
        assert_eq!(text.lines().count(), 1, "{text}");
    }

    #[tokio::test]
    async fn logs_a_body_dropped_before_it_ends() {
        let captured = Captured::default();
        let _guard = tracing::subscriber::set_default(subscriber(&captured));

        let service = tower::service_fn(|_: http::Request<String>| async {
            Ok::<_, Infallible>(http::Response::new(Full::new(Bytes::from("x"))))
        });
        let response = LogLayer.layer(service).oneshot(request()).await.unwrap();
        drop(response);

        let text = captured.text();
        assert!(text.contains("code=\"CANCELLED\""), "{text}");
        assert!(text.contains("note=\"the response ended early\""), "{text}");
        assert_eq!(text.lines().count(), 1, "{text}");
    }
}
