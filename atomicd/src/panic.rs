//! Turns a handler panic into a gRPC `INTERNAL` response (docs/sidecar.md SD2).
//!
//! Many libatomic handlers `unwrap()` a request's `repository`, so a malformed
//! request panics the handler. [`CatchPanicLayer`] catches that panic on the
//! handler's future and answers with [`PANIC_MESSAGE`] instead, so the
//! connection, and the process, carry on.
//!
//! The layer covers the future that produces the response, which is where a
//! unary handler, and a streaming handler's setup, run. A panic later, while a
//! server-streaming response's body is polled, is not caught here: the stream
//! is reset instead, and the connection and the process still carry on.

use std::future::Future;
use std::panic::AssertUnwindSafe;
use std::pin::Pin;
use std::task::{Context, Poll};

use futures_util::FutureExt;
use tower::{Layer, Service};

/// The message of the `INTERNAL` status a panicking handler answers with.
pub const PANIC_MESSAGE: &str = "atomicd: the handler panicked";

/// Wraps a service in [`CatchPanic`].
#[derive(Debug, Clone, Copy, Default)]
pub struct CatchPanicLayer;

impl<S> Layer<S> for CatchPanicLayer {
    type Service = CatchPanic<S>;

    fn layer(&self, inner: S) -> Self::Service {
        CatchPanic { inner }
    }
}

/// A service whose panics, in `call` or in the future it returns, become a
/// gRPC `INTERNAL` response.
#[derive(Debug, Clone)]
pub struct CatchPanic<S> {
    inner: S,
}

type BoxFuture<T> = Pin<Box<dyn Future<Output = T> + Send>>;

impl<S, ReqBody, ResBody> Service<http::Request<ReqBody>> for CatchPanic<S>
where
    S: Service<http::Request<ReqBody>, Response = http::Response<ResBody>>,
    S::Future: Send + 'static,
    S::Error: Send + 'static,
    ResBody: Default + Send + 'static,
{
    type Response = http::Response<ResBody>;
    type Error = S::Error;
    type Future = BoxFuture<Result<Self::Response, Self::Error>>;

    fn poll_ready(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), Self::Error>> {
        self.inner.poll_ready(cx)
    }

    fn call(&mut self, request: http::Request<ReqBody>) -> Self::Future {
        let inner = &mut self.inner;
        match std::panic::catch_unwind(AssertUnwindSafe(|| inner.call(request))) {
            Ok(future) => Box::pin(async move {
                match AssertUnwindSafe(future).catch_unwind().await {
                    Ok(result) => result,
                    Err(_) => Ok(panicked()),
                }
            }),
            Err(_) => Box::pin(std::future::ready(Ok(panicked()))),
        }
    }
}

/// A trailers-only gRPC response: the status rides in the headers, and the
/// body is empty.
fn panicked<B: Default>() -> http::Response<B> {
    let (parts, _) = tonic::Status::internal(PANIC_MESSAGE)
        .into_http()
        .into_parts();
    http::Response::from_parts(parts, B::default())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::convert::Infallible;
    use tower::ServiceExt;

    /// The layer needs only a body with a default, so a String will do.
    type Body = String;

    /// A service that panics on `/panic`, and answers 200 otherwise.
    #[derive(Clone)]
    struct PanicsOnPath;

    impl Service<http::Request<()>> for PanicsOnPath {
        type Response = http::Response<Body>;
        type Error = Infallible;
        type Future = BoxFuture<Result<Self::Response, Infallible>>;

        fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
            Poll::Ready(Ok(()))
        }

        fn call(&mut self, request: http::Request<()>) -> Self::Future {
            Box::pin(async move {
                if request.uri().path() == "/panic" {
                    panic!("the handler unwrapped a None");
                }
                Ok(http::Response::new(Body::new()))
            })
        }
    }

    fn request(path: &str) -> http::Request<()> {
        http::Request::builder().uri(path).body(()).unwrap()
    }

    fn grpc_status(response: &http::Response<Body>) -> Option<(String, String)> {
        let headers = response.headers();
        let code = headers.get("grpc-status")?.to_str().ok()?.to_owned();
        let message = headers.get("grpc-message")?.to_str().ok()?.to_owned();
        Some((code, message))
    }

    #[tokio::test]
    async fn a_panic_becomes_internal_and_the_service_keeps_working() {
        let mut service = CatchPanicLayer.layer(PanicsOnPath);

        let response = service
            .ready()
            .await
            .unwrap()
            .call(request("/panic"))
            .await
            .unwrap();
        let (code, message) = grpc_status(&response).expect("a gRPC status in the headers");
        assert_eq!(code, (tonic::Code::Internal as i32).to_string());
        assert_eq!(
            percent_decode(&message),
            PANIC_MESSAGE,
            "the message names the panic"
        );

        // The same service, after the panic, still answers.
        let response = service
            .ready()
            .await
            .unwrap()
            .call(request("/ok"))
            .await
            .unwrap();
        assert_eq!(response.status(), http::StatusCode::OK);
        assert!(grpc_status(&response).is_none());
    }

    #[tokio::test]
    async fn a_panic_in_call_itself_becomes_internal() {
        let mut service = CatchPanicLayer.layer(PanicsInCall);
        let response = service
            .ready()
            .await
            .unwrap()
            .call(request("/x"))
            .await
            .unwrap();
        let (code, _) = grpc_status(&response).expect("a gRPC status in the headers");
        assert_eq!(code, (tonic::Code::Internal as i32).to_string());
    }

    #[derive(Clone)]
    struct PanicsInCall;

    impl Service<http::Request<()>> for PanicsInCall {
        type Response = http::Response<Body>;
        type Error = Infallible;
        type Future = std::future::Ready<Result<Self::Response, Infallible>>;

        fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
            Poll::Ready(Ok(()))
        }

        fn call(&mut self, _: http::Request<()>) -> Self::Future {
            panic!("panicked before returning a future");
        }
    }

    /// grpc-message is percent-encoded; the panic message has spaces and a
    /// colon only.
    fn percent_decode(message: &str) -> String {
        message.replace("%20", " ").replace("%3A", ":")
    }
}
