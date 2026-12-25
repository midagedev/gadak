//! GDK-2205 against a real WebSocket server on loopback. A "shell" here
//! prints its own name for as long as somebody is attached to it.
use std::collections::BTreeSet;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use futures_util::{SinkExt, StreamExt};
use shell_socket::{Event, IntoClientRequest, Outgoing, Slot, NOT_OPEN};
use tokio::net::TcpListener;
use tokio::time::{sleep, timeout};
use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
use tokio_tungstenite::tungstenite::Message;

/// What the serve sees: who is attached, and what was typed.
#[derive(Clone, Default)]
struct Serve {
    attached: Arc<Mutex<Vec<String>>>,
    typed: Arc<Mutex<Vec<u8>>>,
}

impl Serve {
    async fn start(&self) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let serve = self.clone();
        tokio::spawn(async move {
            while let Ok((stream, _)) = listener.accept().await {
                tokio::spawn(serve.clone().shell(stream));
            }
        });
        format!("ws://{addr}")
    }

    async fn shell(self, stream: tokio::net::TcpStream) {
        let mut name = String::new();
        let ws = tokio_tungstenite::accept_hdr_async(stream, |req: &Request, res: Response| {
            name = req.uri().path().trim_matches('/').to_string();
            Ok(res)
        })
        .await
        .unwrap();
        self.attached.lock().unwrap().push(name.clone());
        let (mut sink, mut stream) = ws.split();
        loop {
            tokio::select! {
                _ = sleep(Duration::from_millis(5)) => {
                    let line = Message::Binary(name.clone().into_bytes().into());
                    if sink.send(line).await.is_err() { break }
                }
                frame = stream.next() => match frame {
                    Some(Ok(Message::Binary(b))) => self.typed.lock().unwrap().extend_from_slice(&b),
                    Some(Ok(Message::Close(_))) | Some(Err(_)) | None => break,
                    Some(Ok(_)) => {}
                },
            }
        }
        let mut attached = self.attached.lock().unwrap();
        let at = attached.iter().position(|n| *n == name).unwrap();
        attached.remove(at);
    }

    async fn until_attached(&self, want: &[&str]) {
        let wait = async {
            while *self.attached.lock().unwrap() != want {
                sleep(Duration::from_millis(5)).await;
            }
        };
        if timeout(Duration::from_secs(1), wait).await.is_err() {
            panic!("attached: {:?}, want {want:?}", self.attached.lock().unwrap());
        }
    }
}

type Heard = Arc<Mutex<Vec<(u64, String)>>>;

async fn attach(slot: &Slot, base: &str, shell: &str, heard: &Heard) -> u64 {
    let claim = slot.claim();
    let request = format!("{base}/{shell}").into_client_request().unwrap();
    let socket = claim.dial(request).await.unwrap();
    let (id, heard) = (socket.id, heard.clone());
    tokio::spawn(socket.run(move |event| {
        let what = match event {
            Event::Binary(b) => String::from_utf8(b).unwrap(),
            Event::Text(t) => t,
            Event::Close => "close".into(),
        };
        heard.lock().unwrap().push((id, what));
    }));
    id
}

#[tokio::test(flavor = "multi_thread")]
async fn a_closed_socket_leaves_the_serve_and_goes_quiet() {
    let (serve, slot, heard) = (Serve::default(), Slot::new(), Heard::default());
    let base = serve.start().await;
    let id = attach(&slot, &base, "a", &heard).await;
    serve.until_attached(&["a"]).await;
    slot.close(Some(id));
    serve.until_attached(&[]).await;
    sleep(Duration::from_millis(50)).await;
    assert_eq!(heard.lock().unwrap().last().unwrap(), &(id, "close".to_string()));
    let len = heard.lock().unwrap().len();
    sleep(Duration::from_millis(50)).await;
    assert_eq!(heard.lock().unwrap().len(), len);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_switch_and_a_return_leave_one_shell_attached() {
    let (serve, slot, heard) = (Serve::default(), Slot::new(), Heard::default());
    let base = serve.start().await;
    let a = attach(&slot, &base, "a", &heard).await;
    let b = attach(&slot, &base, "b", &heard).await; // no close first: the switch
    serve.until_attached(&["b"]).await;
    // The pane left behind closes late; the shell on screen stays.
    slot.close(Some(a));
    slot.close(Some(b));
    let again = attach(&slot, &base, "b", &heard).await;
    serve.until_attached(&["b"]).await;

    heard.lock().unwrap().clear();
    sleep(Duration::from_millis(50)).await;
    let now: BTreeSet<_> = heard.lock().unwrap().iter().cloned().collect();
    assert_eq!(now, BTreeSet::from([(again, "b".to_string())]));
}

#[tokio::test(flavor = "multi_thread")]
async fn what_was_typed_before_the_close_still_arrives() {
    let (serve, slot, heard) = (Serve::default(), Slot::new(), Heard::default());
    let base = serve.start().await;
    let id = attach(&slot, &base, "a", &heard).await;
    for byte in b"exit\n" {
        slot.send(id, Outgoing::Bytes(vec![*byte])).await.unwrap();
    }
    slot.close(Some(id));
    serve.until_attached(&[]).await;
    assert_eq!(*serve.typed.lock().unwrap(), b"exit\n");
    let late = slot.send(id, Outgoing::Bytes(vec![b'x'])).await;
    assert_eq!(late, Err(NOT_OPEN.to_string()));
}

#[tokio::test(start_paused = true)] // the clock jumps while nothing happens
async fn a_dial_nobody_answers_ends_by_itself() {
    let mute = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("ws://{}/x", mute.local_addr().unwrap());
    let slot = Slot::new();
    let dial = slot.claim().dial(url.into_client_request().unwrap());
    let ended = timeout(Duration::from_secs(60), dial).await.expect("still dialling");
    assert!(ended.is_err());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_dial_nobody_answers_ends_when_it_is_replaced() {
    // Accepts the connection (the backlog does) and never says a word.
    let mute = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("ws://{}/x", mute.local_addr().unwrap());
    let slot = Arc::new(Slot::new());
    let claim = slot.claim();
    let dial = tokio::spawn(claim.dial(url.into_client_request().unwrap()));
    sleep(Duration::from_millis(50)).await;
    let _next = slot.claim();
    let ended = timeout(Duration::from_secs(1), dial).await.expect("still dialling").unwrap();
    assert_eq!(ended.err(), Some(NOT_OPEN.to_string()));
}
