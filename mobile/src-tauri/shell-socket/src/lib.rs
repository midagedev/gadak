//! One PTY socket at a time, and it really ends (GDK-2205).
//!
//! A socket lives exactly as long as its entry in the `Slot`. The task that
//! pumps it holds receivers only: it used to keep a clone of its own sender,
//! so closing never reached it, and the old shell went on printing into the
//! pane beside the new one. Every socket has a number, and whoever reports
//! its events passes that number on, because a socket's last words can arrive
//! after its successor's first.
use std::future::Future;
use std::sync::Mutex;
use std::time::Duration;

use futures_util::{SinkExt, StreamExt};
use tokio::net::TcpStream;
use tokio::sync::{mpsc, oneshot};
use tokio_tungstenite::tungstenite::Message;
use tokio_tungstenite::{connect_async, MaybeTlsStream, WebSocketStream};

pub use tokio_tungstenite::tungstenite::client::IntoClientRequest;
pub use tokio_tungstenite::tungstenite::handshake::client::Request;
pub use tokio_tungstenite::tungstenite::http::HeaderValue;

pub const NOT_OPEN: &str = "shell socket is not open";

/// As long as lib/api.ts gives a connection (GDK-2207).
const DIAL: Duration = Duration::from_secs(10);

/// How long a closed socket may take to send what was typed last and say
/// goodbye. A peer that no longer reads would otherwise keep it for good.
const GOODBYE: Duration = Duration::from_secs(2);

pub enum Outgoing {
    Bytes(Vec<u8>),
    Text(String),
}

pub enum Event {
    Binary(Vec<u8>),
    Text(String),
    Close,
}

struct Entry {
    id: u64,
    tx: mpsc::Sender<Outgoing>,
    /// Dropped with the entry, which is the signal.
    _alive: oneshot::Sender<()>,
}

struct State {
    last: u64,
    open: Option<Entry>,
}

pub struct Slot(Mutex<State>);

/// The right to be the open socket, from before the dial. It ends when the
/// slot is closed or claimed again, even while the dial is still going.
pub struct Claim {
    pub id: u64,
    rx: mpsc::Receiver<Outgoing>,
    alive: oneshot::Receiver<()>,
}

pub struct Socket {
    pub id: u64,
    ws: WebSocketStream<MaybeTlsStream<TcpStream>>,
    rx: mpsc::Receiver<Outgoing>,
    alive: oneshot::Receiver<()>,
}

impl Default for Slot {
    fn default() -> Self {
        Self::new()
    }
}

impl Slot {
    pub const fn new() -> Self {
        Slot(Mutex::new(State { last: 0, open: None }))
    }

    /// Takes the slot; whatever held it is closed.
    pub fn claim(&self) -> Claim {
        let (tx, rx) = mpsc::channel(64);
        let (alive_tx, alive) = oneshot::channel();
        let mut state = self.0.lock().unwrap();
        state.last += 1;
        let id = state.last;
        state.open = Some(Entry { id, tx, _alive: alive_tx });
        Claim { id, rx, alive }
    }

    /// Closes socket `id`, or whichever is open for `None`. A late close of a
    /// socket that was replaced meanwhile does not touch its successor.
    pub fn close(&self, id: Option<u64>) {
        let mut state = self.0.lock().unwrap();
        if id.is_none() || state.open.as_ref().map(|e| e.id) == id {
            state.open = None;
        }
    }

    pub async fn send(&self, id: u64, message: Outgoing) -> Result<(), String> {
        // Cloned out of the lock before awaiting, and dropped with this call.
        let tx = match self.0.lock().unwrap().open.as_ref() {
            Some(entry) if entry.id == id => entry.tx.clone(),
            _ => return Err(NOT_OPEN.into()),
        };
        tx.send(message).await.map_err(|_| NOT_OPEN.to_string())
    }
}

impl Claim {
    pub async fn dial(mut self, request: Request) -> Result<Socket, String> {
        tokio::select! {
            biased;
            _ = &mut self.alive => Err(NOT_OPEN.into()),
            _ = tokio::time::sleep(DIAL) => Err("the shell did not answer".into()),
            dialled = connect_async(request) => {
                let (ws, _) = dialled.map_err(|e| e.to_string())?;
                Ok(Socket { id: self.id, ws, rx: self.rx, alive: self.alive })
            }
        }
    }
}

impl Socket {
    /// Runs until either side closes; the last event is always `Close`.
    pub fn run(self, emit: impl Fn(Event) + Send + Sync) -> impl Future<Output = ()> + Send {
        let Socket { ws, mut rx, alive, .. } = self;
        async move {
            let pump = async {
                let (mut sink, mut stream) = ws.split();
                loop {
                    tokio::select! {
                        // None: the slot let go, and everything queued is out.
                        outgoing = rx.recv() => {
                            let Some(message) = outgoing else { break };
                            let message = match message {
                                Outgoing::Bytes(b) => Message::Binary(b.into()),
                                Outgoing::Text(t) => Message::Text(t.into()),
                            };
                            if sink.send(message).await.is_err() {
                                break;
                            }
                        }
                        frame = stream.next() => match frame {
                            None | Some(Err(_)) | Some(Ok(Message::Close(_))) => break,
                            Some(Ok(Message::Binary(b))) => emit(Event::Binary(b.to_vec())),
                            Some(Ok(Message::Text(t))) => emit(Event::Text(t.to_string())),
                            // Tungstenite queues the Pong itself; it flushes on the
                            // next write, and a shell is never long without one.
                            Some(Ok(_)) => {}
                        },
                    }
                }
                let _ = sink.close().await;
            };
            let overdue = async {
                let _ = alive.await;
                tokio::time::sleep(GOODBYE).await;
            };
            tokio::select! {
                _ = pump => {}
                _ = overdue => {}
            }
            emit(Event::Close);
        }
    }
}
