package com.desklink.client.net

import android.content.Context
import android.util.Log
import com.desklink.client.LOG_TAG
import com.desklink.client.R
import android.view.Surface
import com.desklink.client.audio.AudioPlayer
import com.desklink.client.audio.MicCapture
import com.desklink.client.audio.MicPolicy
import com.desklink.client.crypto.SessionCrypto
import com.desklink.client.model.AppEntry
import com.desklink.client.model.B64
import com.desklink.client.model.ClipboardImages
import com.desklink.client.model.ClipboardText
import com.desklink.client.model.CursorShape
import com.desklink.client.model.Envelope
import com.desklink.client.model.ImageAssembler
import com.desklink.client.model.ImagePart
import kotlinx.coroutines.channels.BufferOverflow
import com.desklink.client.model.ErrorInfo
import com.desklink.client.model.ErrorReason
import com.desklink.client.model.Hello
import com.desklink.client.model.Health
import com.desklink.client.model.HostProfile
import com.desklink.client.model.InputEvent
import com.desklink.client.model.Launch
import com.desklink.client.model.LevelInfo
import com.desklink.client.model.MouseInfo
import com.desklink.client.model.MsgType
import com.desklink.client.model.ProtocolJson
import com.desklink.client.model.ScreenMode
import com.desklink.client.model.SessionInfo
import com.desklink.client.model.StreamChange
import com.desklink.client.model.StreamPreset
import com.desklink.client.model.TileFrame
import com.desklink.client.model.TileGrid
import com.desklink.client.model.TileWire
import com.desklink.client.model.TilesChange
import com.desklink.client.video.GuidedRenderer
import com.desklink.client.model.TypeText
import com.desklink.client.model.levelToRemember
import com.desklink.client.video.HardwareDecoder
import com.desklink.client.video.TileLayer
import com.desklink.client.video.TileOverlay
import com.desklink.client.video.VideoOverlay
import com.desklink.client.video.VideoRendering
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.flow.flatMapLatest
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.flow.runningFold
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.JsonObject
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicReference
import com.desklink.client.model.ScaleChange
import com.desklink.client.model.KeepAwakeChange
import com.desklink.client.model.LockAfterChange
import com.desklink.client.model.DeskChange
import com.desklink.client.model.MirrorChange
import com.desklink.client.model.PrimaryChange
import com.desklink.client.model.Resize
import com.desklink.client.model.StreamSize
import com.desklink.client.model.MicChange
import com.desklink.client.model.MaxFps
import com.desklink.client.video.DecoderReport
import com.desklink.client.video.RebuildLimit
import android.os.SystemClock
import kotlinx.coroutines.flow.getAndUpdate

/**
 * One connection to a host: the control WebSocket, the UDP transport and the
 * decoder. The stream counts as up once the host's first UDP datagram
 * arrives. The decoder exists while both the session description and the
 * SurfaceView's surface are available; with [sharperColours] it renders
 * through a [GuidedRenderer] onto that surface.
 */
class StreamSession(
    private val context: Context,
    profile: HostProfile,
    private val peerKey: ByteArray,
    preset: StreamPreset,
    codec: String,
    /** The auto-quality level to start at, from the last session on this network. */
    private var startLevel: LevelInfo?,
    parent: CoroutineScope,
    /**
     * Whether the tablet plays the desktop's sound. The hello asks for the
     * sound only then, since the host moves it off the desk's speakers for a
     * session that asks; [setPlayAudio] switches it during the session.
     */
    playAudio: Boolean = true,
    /** What to show: a [ScreenMode] value. */
    screen: String = ScreenMode.AUTO,
    /** The own screen's scale to ask for; 0 lets the host choose. */
    scale: Double = 0.0,
    /** How long the computer stays awake after the session: a KeepAwake value. */
    keepAwake: Int = 0,
    /** Whether the desk locks when the session ends. */
    lockAfter: Boolean = false,
    /** Whether to ask for the desk's virtual microphone and stream this tablet's into it. */
    mic: Boolean = false,
    /** Whether the app may record now; checked whenever capture would start. */
    private val micPermitted: () -> Boolean = { false },
    /**
     * Whether the GPU renderer rebuilds chroma from luma ("Sharp Colour").
     * When it cannot start or keep up, the session draws directly instead.
     */
    sharperColours: Boolean = false,
    /** The stream view's size, which the stream and own screen take; null asks for the preset's. */
    viewSize: StreamSize? = null,
    /** The host's monitor last chosen to mirror; null lets the host choose. */
    monitor: String? = null,
    /**
     * Whether to ask for exact tiles of the parts of the screen that stopped
     * changing ("Exact text when still"). Only the GPU renderer can draw them
     * frame by frame, so they need [sharperColours].
     */
    exactText: Boolean = false,
    /** False keeps GNOME's top bar on the desk beside the own screen; null lets the host choose. */
    primary: Boolean? = null,
    /** Whether the own screen turns the desk's monitors off as the session starts. */
    deskOff: Boolean? = null,
    /**
     * Asks every known address of a host for /health with the pinned
     * certificate and returns the host reached at the first that answers,
     * saved with the addresses it reports; null when none answers. Reconnects
     * use it, because the tablet may have moved to another network. An
     * address in the set given is used only when no other answers.
     */
    private val reach: suspend (HostProfile, Set<String>) -> Pair<HostProfile, Health>?,
    /** Takes the desk pointer's shape ([MsgType.CURSOR]), on the control connection's thread. */
    private val onPointerShape: (CursorShape) -> Unit = {},
    /** Takes where the desk reports its pointer ([Wire.TYPE_CURSOR]), on the network thread. */
    private val onPointerAt: (Int, Int) -> Unit = { _, _ -> },
) {
    /** The host's name, for the HUD. */
    val hostName: String = profile.name

    /** The host's profile ID, whose settings the HUD shows and changes. */
    val hostId: String = profile.id

    private val hellos = HelloBuilder(
        codec, preset, playAudio, screen, scale, keepAwake, lockAfter, viewSize, monitor, mic,
        tiles = sharperColours && exactText, primary = primary, deskOff = deskOff,
    )

    @Volatile
    private var playAudio = playAudio

    @Volatile
    private var exactText = exactText

    // Whether this connection's hello asked for exact tiles: the host keeps
    // them off for a connection whose hello did not.
    @Volatile
    private var connectionTiles = false

    private val _sharperColours = MutableStateFlow(sharperColours)
    /** Whether the session draws through the GPU renderer that sharpens coloured edges, as the user set it. */
    val sharperColours: StateFlow<Boolean> = _sharperColours

    /** Where the session is: connecting, streaming, failed with a message, or closed. */
    sealed interface State {
        /** Waiting for /health, the WebSocket, the session message or the first UDP datagram. */
        data object Connecting : State

        /**
         * The host's datagrams arrive over UDP, so video can flow; [info] is
         * the latest session description.
         */
        data class Streaming(val info: SessionInfo) : State

        /** The connection dropped and the session is connecting again. */
        data class Reconnecting(val attempt: Int, val of: Int) : State

        /** The session ended with an error to show. */
        data class Failed(val message: String) : State

        /** The session ended normally. */
        data object Closed : State
    }

    /**
     * One connection attempt: the address it reached and, once open, its
     * WebSocket. Callbacks of an attempt that is no longer [link] are ignored.
     */
    private class Link(val ip: String) {
        @Volatile
        var control: ControlSession? = null
    }

    private val scope = CoroutineScope(parent.coroutineContext + SupervisorJob())
    private val _state = MutableStateFlow<State>(State.Connecting)
    /** The session state. */
    val state: StateFlow<State> = _state

    private val _apps = MutableStateFlow<List<AppEntry>>(emptyList())
    /** The host's app drawer, pinned apps first. */
    val apps: StateFlow<List<AppEntry>> = _apps

    private val _hostClipboard = MutableSharedFlow<String>(extraBufferCapacity = 4)
    /** Clipboard text from the host. */
    val hostClipboard: SharedFlow<String> = _hostClipboard

    // One image is enough to keep: a newer one replaces it on the clipboard anyway.
    private val _hostClipboardImage = MutableSharedFlow<ByteArray>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    /** Clipboard images from the host, as PNG. */
    val hostClipboardImage: SharedFlow<ByteArray> = _hostClipboardImage
    private val images = ImageAssembler(ClipboardImages.DEFAULT_LIMIT)

    /** The largest clipboard image the host takes, from the latest session description; 0 means text only. */
    @Volatile
    var hostImageLimit: Int = 0
        private set

    private val _notices = MutableSharedFlow<String>(extraBufferCapacity = 4)
    /** Host errors that do not end the session, such as a failed launch. */
    val notices: SharedFlow<String> = _notices

    private val transport = MutableStateFlow<UdpTransport?>(null)

    /** Link numbers for the HUD. */
    @OptIn(ExperimentalCoroutinesApi::class)
    val stats: StateFlow<LinkStats> = transport
        .flatMapLatest { it?.stats ?: flowOf(LinkStats()) }
        .stateIn(scope, SharingStarted.Eagerly, LinkStats())

    /** The last minute of [stats], a sample a second, for the HUD's charts; it spans reconnects. */
    @OptIn(ExperimentalCoroutinesApi::class)
    val history: StateFlow<StatsHistory> = transport
        .flatMapLatest { it?.samples ?: emptyFlow() }
        .runningFold(StatsHistory()) { history, sample -> history + sample }
        .stateIn(scope, SharingStarted.Eagerly, StatsHistory())

    /** The host as last reached; a reconnect may find it at another address. */
    @Volatile
    private var host: HostProfile = profile

    /** The current connection attempt; null between reconnect attempts. */
    @Volatile
    private var link: Link? = null

    // WebSockets of attempts given up while the session reconnects. They stay
    // open until a new connection has replaced them on the host, which then
    // keeps the desktop as it is instead of ending the session in between.
    private val retired = mutableListOf<ControlSession>()

    private val decoder = AtomicReference<HardwareDecoder?>(null)
    private val renderer = AtomicReference<GuidedRenderer?>(null)
    private var surface: Surface? = null

    @Volatile
    private var info: SessionInfo? = null

    // Why the GPU renderer is off for the rest of this session, once it failed.
    @Volatile
    private var guidedOffReason: String? = null

    @Volatile
    private var overlay: VideoOverlay? = null

    // Draws the exact tiles of the current connection while the host sends them.
    @Volatile
    private var tiles: TileOverlay? = null
    private var tilesSession = -1L

    private val _rendering = MutableStateFlow(if (sharperColours) VideoRendering.Guided() else VideoRendering.Direct)
    /** How the video is drawn, with the GPU renderer's timing, for the stats overlay. */
    val rendering: StateFlow<VideoRendering> = _rendering

    private val _exactTiles = MutableStateFlow<ExactTileStats?>(null)
    /** The exact tiles drawn over the video and the frames that hid them, once a second; null while the host sends none. */
    val exactTiles: StateFlow<ExactTileStats?> = _exactTiles

    private val _decoderReport = MutableStateFlow<DecoderReport?>(null)
    /** The running decoder and what it reports about itself, for the stats overlay. */
    val decoderReport: StateFlow<DecoderReport?> = _decoderReport

    // Lost frames and keyframe requests, kept across reconnects.
    private val counters = MediaCounters()
    private val rebuilds = RebuildLimit()

    private val _maxFps = MutableStateFlow(0)
    /** The frame-rate cap this session asks the host for (max_fps), 0 for none. */
    val maxFps: StateFlow<Int> = _maxFps

    @Volatile
    private var everStreamed = false

    // Addresses where this session got the WebSocket but no UDP datagram, and
    // why the last one failed. A LAN address can answer HTTPS first while a
    // firewall drops its UDP that a slower VPN address carries, so reconnects
    // try the host's other addresses before these.
    private val mediaFailed: MutableSet<String> = ConcurrentHashMap.newKeySet()

    @Volatile
    private var mediaFailure: String? = null
    private var receivedBefore = 0L

    // Read by the transport's thread for every sound packet.
    @Volatile
    private var audioPlayer: AudioPlayer? = null
    private var micCapture: MicCapture? = null

    @Volatile
    private var foreground = true

    @Volatile
    private var closing = false

    @Volatile
    private var attempt: CompletableDeferred<Boolean>? = null
    private var reconnectJob: Job? = null

    /** Checks /health, then opens the authenticated WebSocket. */
    fun connect() {
        scope.launch { open(again = false) }
        scope.launch {
            while (true) {
                delay(TILE_STATS_MS)
                _exactTiles.value = tiles?.layer?.let { ExactTileStats(it.shown, counters.tileFramesHidden.get()) }
            }
        }
    }

    /**
     * Opens one connection. The first goes to the address Connect reached;
     * a reconnect asks every known address again ([reach]) and uses the one
     * that answers for both the WebSocket and UDP. A failure before the
     * WebSocket ends the session unless it is reconnecting.
     */
    private suspend fun open(again: Boolean) {
        val fingerprint = host.fingerprint ?: return fail(context.getString(R.string.msg_not_paired))
        val peerId = host.peerId ?: return fail(context.getString(R.string.msg_not_paired))
        val from = host
        val (target, health) = try {
            if (again) {
                reach(from, mediaFailed.toSet()) ?: throw IOException(context.getString(R.string.err_no_address, from.candidates().joinToString()))
            } else {
                from to ControlClient(context, from.ip, from.port, fingerprint).health()
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            if (closing) return
            val message = context.getString(R.string.err_unreachable, from.ip, from.port, e.message ?: "")
            if (attempt?.complete(false) == null) fail(message)
            return
        }
        // Before the stream ever worked, an address whose UDP failed comes back
        // only when no other answers, and it would fail the same way again.
        if (again && !everStreamed && target.ip in mediaFailed) {
            return fail(mediaFailure ?: context.getString(R.string.err_no_media, target.ip, target.port))
        }
        val token = SessionCrypto.authToken(peerId, peerKey, health.timeMs / 1000)
        val l = Link(target.ip)
        synchronized(this) {
            if (closing) return
            retire()
            host = target
            link = l
        }
        ControlClient(context, target.ip, target.port, fingerprint).openSession(token, listenerFor(l))
    }

    /**
     * Connects again after the link dropped, as when the tablet changes
     * networks, the host restarts its daemon or UDP stops arriving, keeping
     * the stream screen up.
     */
    @Synchronized
    private fun reconnect(reason: String) {
        retire()
        stopMedia()
        if (reconnectJob?.isActive == true) return
        reconnectJob = scope.launch {
            for ((i, wait) in RECONNECT_DELAYS_MS.withIndex()) {
                _state.value = State.Reconnecting(i + 1, RECONNECT_DELAYS_MS.size)
                delay(wait)
                if (closing) return@launch
                val a = CompletableDeferred<Boolean>()
                attempt = a
                open(again = true)
                val ok = a.await()
                attempt = null
                if (ok) return@launch
                retire()
                stopMedia()
            }
            fail(context.getString(R.string.err_connection_lost, reason))
        }
    }

    // Stops listening to the current attempt; its open WebSocket closes once
    // another has taken over or the session ends.
    @Synchronized
    private fun retire() {
        val l = link ?: return
        link = null
        l.control?.let(retired::add)
    }

    @Synchronized
    private fun closeRetired() {
        retired.forEach { it.close() }
        retired.clear()
    }

    private fun listenerFor(l: Link) = object : ControlClient.Listener {
        private val current get() = link === l && !closing

        override fun onOpen(session: ControlSession) {
            // Hello goes out on the socket that opened, and only while its
            // attempt is current; a late one from an attempt given up closes.
            val mine = synchronized(this@StreamSession) {
                (link === l && !closing).also { ok ->
                    if (ok) {
                        l.control = session
                        val hello = hellos.build(startLevel)
                        connectionTiles = hello.tiles
                        session.send(MsgType.HELLO, ProtocolJson.encodeToJsonElement(Hello.serializer(), hello))
                    }
                }
            }
            if (!mine) session.close()
        }

        override fun onMessage(envelope: Envelope) {
            if (current) onEnvelope(l, envelope)
        }

        override fun onBinary(bytes: ByteArray) {
            if (current) onTileMessage(bytes)
        }

        override fun onClosed(reason: String) {
            if (!current) return
            if (attempt?.complete(false) != null) return
            if (_state.value !is State.Failed) _state.value = State.Closed
            stopMedia()
        }

        override fun onFailure(message: String, retryable: Boolean) {
            if (!current) return
            when {
                attempt != null -> attempt?.complete(false)
                retryable && everStreamed && !closing -> reconnect(message)
                else -> fail(message)
            }
        }
    }

    private fun onEnvelope(l: Link, envelope: Envelope) {
        val payload = envelope.payload ?: JsonObject(emptyMap())
        when (envelope.type) {
            MsgType.SESSION -> onSessionInfo(l, ProtocolJson.decodeFromJsonElement(SessionInfo.serializer(), payload))
            MsgType.APPS -> _apps.value = ProtocolJson.decodeFromJsonElement(ListSerializer(AppEntry.serializer()), payload)
            MsgType.CLIPBOARD -> onClipboard(ProtocolJson.decodeFromJsonElement(ClipboardText.serializer(), payload))
            MsgType.CURSOR -> onPointerShape(ProtocolJson.decodeFromJsonElement(CursorShape.serializer(), payload))
            MsgType.ERROR -> {
                val error = ProtocolJson.decodeFromJsonElement(ErrorInfo.serializer(), payload)
                when {
                    error.reason == ErrorReason.REPLACED -> endTakenOver(error.message)
                    _state.value is State.Streaming -> _notices.tryEmit(error.message)
                    else -> fail(error.message)
                }
            }
        }
    }

    /** Takes clipboard text, or one part of a clipboard image, from the host. */
    private fun onClipboard(c: ClipboardText) {
        if (!c.isImage) {
            _hostClipboard.tryEmit(c.text)
            return
        }
        when (val r = images.add(c)) {
            is ImagePart.Done -> _hostClipboardImage.tryEmit(r.png)
            is ImagePart.Dropped -> Log.d(LOG_TAG, "clipboard image from the host dropped: ${r.reason}")
            ImagePart.Pending -> Unit
        }
    }

    /**
     * Takes a session description. The first of a connection starts the UDP
     * transport; the stream shows once the host's first datagram arrived
     * ([mediaReady]), so a blocked UDP path never looks like a frozen stream.
     */
    @Synchronized
    private fun onSessionInfo(l: Link, si: SessionInfo) {
        if (link !== l) return
        val previous = info
        info = si
        hostImageLimit = si.clipboardImages
        val t = transport.value ?: run {
            val nonce = B64.decode(si.hostNonce ?: return fail(context.getString(R.string.err_pair_protocol)))
            // A new connection's host knows nothing of the cap yet.
            _maxFps.value.takeIf { it > 0 }?.let { sendMaxFps(it) }
            startTransport(l, si, nonce)
        }
        if (t.ready) _state.value = State.Streaming(si)
        // A reconnect starts where auto quality has settled, but at the full size.
        levelToRemember(si)?.let { startLevel = it }
        // A new connection or stream size gets its tile overlay before the
        // old renderer goes, so the old overlay does not ask for its tiles again.
        updateTiles(si)
        if (previous == null || decoder.get() == null || previous.width != si.width || previous.height != si.height || previous.codec != si.codec) {
            restartDecoder()
        }
        updateMic()
        updateAudio()
    }

    /**
     * Starts or stops capturing the microphone to match the switch, the
     * host's report, the app's place in the foreground and the permission
     * ([MicPolicy.capture]). Capture stops with the transport, so a reconnect
     * starts it again once the new session reports the microphone.
     */
    @Synchronized
    private fun updateMic() {
        val want = transport.value != null && MicPolicy.capture(hellos.mic, info?.mic, foreground, micPermitted())
        if (want == (micCapture != null)) return
        if (!want) {
            micCapture?.stop()
            micCapture = null
            return
        }
        lateinit var c: MicCapture
        c = MicCapture(
            context,
            onFrame = { micros, frame -> transport.value?.sendMicrophone(micros, frame) },
            onFailure = { message ->
                _notices.tryEmit(context.getString(R.string.msg_mic_failed, message))
                scope.launch { micFailed(c) }
            },
        )
        micCapture = c
        c.start()
    }

    // A capture that failed is forgotten, so the next change can try again.
    @Synchronized
    private fun micFailed(c: MicCapture) {
        if (micCapture === c) micCapture = null
    }

    /**
     * Keeps a tile overlay for the stream the host describes while it sends
     * exact tiles, new for each connection and stream size, whose tile
     * numbers start afresh.
     */
    private fun updateTiles(si: SessionInfo) {
        val wanted = si.tiles && guidedOffReason == null && _sharperColours.value
        val current = tiles
        if (wanted && current != null && tilesSession == si.sessionId && current.layer.grid == TileGrid(si.width, si.height)) return
        val next = if (wanted) {
            lateinit var o: TileOverlay
            val layer = TileLayer(
                TileGrid(si.width, si.height),
                onStartOver = { tilesLost(o) },
                onHidden = { counters.tileFramesHidden.incrementAndGet() },
            )
            o = TileOverlay(layer, onLost = { tilesLost(o) }, redraw = ::redrawVideo)
            o
        } else {
            null
        }
        tiles = next
        tilesSession = si.sessionId
        counters.exactTiles = next != null
        setVideoOverlay(next)
    }

    /** Hands a UDP packet's tile invalidations to the current tile overlay, as [onTileMessage] does a tile_frame. */
    private fun onTileFrames(frames: List<TileFrame>) {
        val layer = tiles?.layer ?: return
        if (layer.onFrames(frames)) redrawVideo()
    }

    /** Hands a tile message to the current tile overlay; a redraw shows tiles that can go on screen now. */
    private fun onTileMessage(bytes: ByteArray) {
        val layer = tiles?.layer ?: return
        val redraw = when (bytes.firstOrNull()?.toInt()) {
            TileWire.KIND_FRAME -> TileWire.parseFrame(bytes)?.let(layer::onFrame) ?: false
            TileWire.KIND_DATA -> TileWire.parseData(bytes)?.takeIf { it.grid == layer.grid }?.let { layer.onTiles(it.tiles) } ?: false
            else -> false
        }
        if (redraw) redrawVideo()
    }

    /**
     * Asks the host to send every tile again: a new renderer has none of the
     * tiles the old one drew, or the overlay dropped tiles after an
     * invalidation that never arrived.
     */
    private fun tilesLost(o: TileOverlay) {
        if (tiles === o && guidedOffReason == null && !closing) {
            send(MsgType.TILES, ProtocolJson.encodeToJsonElement(TilesChange.serializer(), TilesChange(true)))
        }
    }

    private fun startTransport(l: Link, si: SessionInfo, nonce: ByteArray): UdpTransport {
        val keys = SessionCrypto.deriveSessionKeys(peerKey, si.sessionId, nonce)
        audioPlayer = if (si.audio && playAudio) AudioPlayer().also { it.start() } else null
        lateinit var t: UdpTransport
        t = UdpTransport(
            l.ip, si.udpPort, si.sessionId, keys, { frame -> decoder.get()?.onFrame(frame) }, scope, receivedBefore,
            audioSink = { p -> audioPlayer?.onPacket(p) },
            onReady = { mediaReady(t) },
            onLost = { ever -> mediaLost(t, l, si.udpPort, ever) },
            counters = counters,
            tileSink = ::onTileFrames,
            cursorSink = onPointerAt,
        )
        transport.value = t
        t.start()
        return t
    }

    /** The host's first datagram arrived: UDP works both ways, so the stream is up. */
    @Synchronized
    private fun mediaReady(t: UdpTransport) {
        if (transport.value !== t) return
        val si = info ?: return
        _state.value = State.Streaming(si)
        everStreamed = true
        link?.ip?.let(mediaFailed::remove)
        attempt?.complete(true)
        // The host has taken this connection's hello, so it already replaced
        // the sessions of earlier attempts; their sockets can go.
        closeRetired()
    }

    /**
     * No datagram from the host in time. A stream that worked reconnects; a
     * reconnect attempt counts as failed and the next one runs; a first
     * connection fails with the reason, since UDP is most likely blocked.
     */
    private fun mediaLost(t: UdpTransport, l: Link, port: Int, everArrived: Boolean) {
        synchronized(this) {
            if (transport.value !== t || closing) return
        }
        // Lift held keys in case only the host's direction is lost.
        t.releaseHeld()
        val reason = if (everArrived) {
            context.getString(R.string.err_media_lost)
        } else {
            context.getString(R.string.err_no_media, l.ip, port)
        }
        Log.w(LOG_TAG, "media path: $reason")
        if (!everArrived) {
            mediaFailed += l.ip
            mediaFailure = reason
        }
        when {
            attempt != null -> attempt?.complete(false)
            everStreamed -> reconnect(reason)
            // UDP never worked at this address; another of the host's may carry it.
            host.candidates().any { it !in mediaFailed } -> reconnect(reason)
            else -> fail(reason)
        }
    }

    private val _firstFrameShown = MutableStateFlow(false)

    /** Whether a frame of this session has reached the screen: the connecting page's last stage. */
    val firstFrameShown: StateFlow<Boolean> = _firstFrameShown

    /** A frame captured at [captureMicros] on the host reached the screen. */
    private fun frameShown(captureMicros: Long) {
        transport.value?.frameShown(captureMicros)
        if (!_firstFrameShown.value) _firstFrameShown.value = true
    }

    /** Gives the session the SurfaceView's surface, or null when it is destroyed. */
    @Synchronized
    fun attachSurface(s: Surface?) {
        surface = s
        restartDecoder()
    }

    @Synchronized
    private fun restartDecoder() {
        // Releasing waits for the old codec, so the new one never competes
        // with it for the hardware decoder; the renderer goes after the
        // codec that draws into it, and frees the SurfaceView's surface.
        decoder.getAndSet(null)?.release()
        renderer.getAndSet(null)?.release()
        val s = surface ?: return
        val si = info ?: return
        val r = if (_sharperColours.value && guidedOffReason == null) startRenderer(s, si) else null
        // The renderer reports each frame itself once it has drawn it.
        val shown: (Long) -> Unit = if (r == null) { { frameShown(it) } } else { {} }
        lateinit var d: HardwareDecoder
        d = HardwareDecoder(
            r?.input ?: s, si.codec, si.width, si.height,
            // Rated for the ladder's top rate, which the stream runs at whenever the link and panel allow.
            fps = maxOf(si.fps, si.levels.firstOrNull()?.fps ?: 0),
            onNeedKeyframe = { transport.value?.requestKeyframe() },
            onFatal = { scope.launch { replaceFailedDecoder(d) } },
            onShown = shown,
            onDecoded = { transport.value?.frameDecoded(it) },
        )
        try {
            d.start()
            _decoderReport.value = d.report
        } catch (e: Exception) {
            Log.e(LOG_TAG, "decoder start failed", e)
            d.release()
            if (HardwareDecoder.isBusy(e)) {
                // A hung codec's release may still be running: neither the
                // renderer nor the setup is to blame, so try again shortly.
                renderer.set(null)
                r?.release()
                scope.launch {
                    delay(BUSY_RETRY_MS)
                    retryBusyDecoder(si)
                }
                return
            }
            if (r != null) {
                // The decoder may refuse the renderer's surface; draw directly instead.
                renderer.set(null)
                r.release()
                drawDirectly("the decoder did not start on the renderer's surface: ${e.message}")
                restartDecoder()
                return
            }
            fail(context.getString(R.string.err_decoder, si.codec, e.message ?: ""))
            return
        }
        decoder.set(d)
        transport.value?.requestKeyframe()
    }

    /** Starts the GPU renderer on the SurfaceView's surface; null, with the reason noted, when it cannot run. */
    private fun startRenderer(s: Surface, si: SessionInfo): GuidedRenderer? {
        lateinit var r: GuidedRenderer
        r = GuidedRenderer(
            s, si.width, si.height,
            onShown = { frameShown(it) },
            onSecond = { second, gpuTimed -> if (renderer.get() === r) _rendering.value = VideoRendering.Guided(second, gpuTimed) },
            onGiveUp = { reason -> scope.launch { rendererGaveUp(r, reason) } },
        )
        r.overlay = overlay
        return try {
            r.start()
            renderer.set(r)
            _rendering.value = VideoRendering.Guided()
            r
        } catch (e: IllegalStateException) {
            drawDirectly(e.message ?: e.toString())
            null
        }
    }

    /** The GPU renderer failed or stayed too slow: this session draws directly from now on. */
    @Synchronized
    private fun rendererGaveUp(r: GuidedRenderer, reason: String) {
        if (renderer.get() !== r) return
        drawDirectly(reason)
        restartDecoder()
    }

    private fun drawDirectly(reason: String) {
        Log.w(LOG_TAG, "sharper colours off for this session, drawing directly: $reason")
        guidedOffReason = reason
        _rendering.value = VideoRendering.FellBack(reason)
        applyTiles()
    }

    /**
     * Asks for exact tiles while Sharper colours, Exact text and a working
     * renderer all allow them, in later hellos and, when this connection's
     * hello asked for them, at once. The direct path cannot tell which frame
     * is on screen, so it cannot take a tile away in time: tiles stop with
     * the renderer. Returns false when this connection would need them but
     * its hello did not ask, so the host keeps them off until a new one.
     */
    @Synchronized
    private fun applyTiles(): Boolean {
        val want = _sharperColours.value && exactText && guidedOffReason == null
        hellos.tiles = want
        if (!want && tiles != null) {
            tiles = null
            counters.exactTiles = false
            setVideoOverlay(null)
        }
        if (want && !connectionTiles) return false
        if (connectionTiles && want != (info?.tiles == true)) {
            send(MsgType.TILES, ProtocolJson.encodeToJsonElement(TilesChange.serializer(), TilesChange(want)))
        }
        return true
    }

    /**
     * Turns the GPU renderer on or off during the session ("Sharper
     * colours"). Turned on, it tries again even if it gave up earlier in the
     * session. Exact tiles stop with it, and come back with it when this
     * connection asked for them.
     */
    @Synchronized
    fun setSharperColours(on: Boolean) {
        if (on == _sharperColours.value) return
        _sharperColours.value = on
        if (on) guidedOffReason = null
        _rendering.value = if (on) VideoRendering.Guided() else VideoRendering.Direct
        applyTiles()
        restartDecoder()
    }

    /**
     * Turns exact tiles on or off during the session ("Exact text when
     * still"). Returns false when this connection cannot draw them because
     * its hello did not ask for them; the next connection does.
     */
    fun setExactText(on: Boolean): Boolean {
        exactText = on
        return applyTiles()
    }

    /**
     * Starts or stops the desktop's sound on the tablet, and asks the host to
     * send it or to give the desk its speakers back ([StreamChange.audio]);
     * later hellos ask the same. Returns false when a host that cannot change
     * the stream during a session ([SessionInfo.stream]) must be connected to
     * again: turning the sound on in a session that started without it.
     * Turning it off there only stops the tablet playing.
     */
    fun setPlayAudio(play: Boolean): Boolean {
        playAudio = play
        hellos.audio = play
        updateAudio()
        val si = info ?: return true
        if (si.stream != true) return !play || si.audio
        val p = hellos.preset
        val change = StreamChange(
            fps = p.fps, qp = p.qp, auto = p.auto, start = startLevel.takeIf { p.auto }, fixed = p.fixed, audio = play,
        )
        send(MsgType.STREAM, ProtocolJson.encodeToJsonElement(StreamChange.serializer(), change))
        return true
    }

    /**
     * Starts or stops playing to match the switch and the host's report, so
     * the sound is heard once a host that started sending it says so.
     * Playback stops with the transport.
     */
    @Synchronized
    private fun updateAudio() {
        val want = transport.value != null && playAudio && info?.audio == true
        if (want == (audioPlayer != null)) return
        if (want) {
            audioPlayer = AudioPlayer().also { it.start() }
        } else {
            audioPlayer?.release()
            audioPlayer = null
        }
    }

    /**
     * Asks the host to change the stream during the session: to [preset],
     * and to [codec], [screen] and [monitor] when they are given. Later
     * hellos ask for them too. Returns false when the host cannot change the
     * stream during a session ([SessionInfo.stream]), so the caller connects
     * again to apply them.
     */
    fun changeStream(preset: StreamPreset, codec: String? = null, screen: String? = null, monitor: String? = null): Boolean {
        hellos.preset = preset
        codec?.let { hellos.codec = it }
        screen?.let { hellos.screen = it }
        monitor?.let { hellos.monitor = it }
        if (info?.stream != true) return false
        val change = StreamChange(
            codec = codec, fps = preset.fps, qp = preset.qp, auto = preset.auto,
            start = startLevel.takeIf { preset.auto }, fixed = preset.fixed, screen = screen, monitor = monitor,
        )
        send(MsgType.STREAM, ProtocolJson.encodeToJsonElement(StreamChange.serializer(), change))
        return true
    }

    /**
     * Draws [o] above the video while the GPU renderer draws it ([rendering]
     * is [VideoRendering.Guided]), in this and every later renderer of the
     * session; null removes it. See docs/android.md.
     */
    fun setVideoOverlay(o: VideoOverlay?) {
        overlay = o
        renderer.get()?.overlay = o
    }

    /** Draws the last video frame again, for an overlay that changed between frames. */
    fun redrawVideo() {
        renderer.get()?.redraw()
    }

    /**
     * Builds a new decoder in place of one that failed or hung, unless
     * decoders have failed too often lately ([RebuildLimit]): then the
     * session ends with a message instead of rebuilding for good while the
     * screen stays frozen.
     */
    @Synchronized
    private fun replaceFailedDecoder(failed: HardwareDecoder) {
        if (decoder.get() !== failed) return
        if (!rebuilds.allow(SystemClock.elapsedRealtime())) {
            Log.w(LOG_TAG, "the decoder failed again after ${RebuildLimit.MAX_REBUILDS} rebuilds within ${RebuildLimit.WINDOW_MS / 60_000} minutes")
            fail(context.getString(R.string.err_decoder_keeps_failing))
            return
        }
        Log.w(LOG_TAG, "replacing the failed decoder")
        restartDecoder()
    }

    /**
     * Starts a decoder again after the hardware was taken, unless meanwhile
     * the stream changed, the surface went or another decoder started; each
     * try counts towards the [RebuildLimit].
     */
    @Synchronized
    private fun retryBusyDecoder(si: SessionInfo) {
        if (closing || decoder.get() != null || surface == null || info !== si) return
        if (!rebuilds.allow(SystemClock.elapsedRealtime())) {
            fail(context.getString(R.string.err_decoder_keeps_failing))
            return
        }
        restartDecoder()
    }

    /** Sends input over UDP. */
    fun sendInput(events: List<InputEvent>) {
        transport.value?.sendInput(*events.toTypedArray())
    }

    /**
     * Releases every key, button and pen contact this tablet holds on the
     * host, after the input already queued, for when keys stop reaching the
     * session: the window lost focus or the HUD took the keyboard.
     */
    fun releaseInput() {
        transport.value?.releaseHeld()
    }

    /** Whether the host types text ([SessionInfo.keysyms]); false until the session is described. */
    val typesText: Boolean get() = info?.keysyms == true

    /** How the desk moves its pointer for a mouse ([SessionInfo.mouse]); null until described or from older hosts. */
    val mouse: MouseInfo? get() = info?.mouse

    /** Whether the host scrolls like a touchpad ([SessionInfo.scrollPx]); false until described. */
    val scrollPx: Boolean get() = info?.scrollPx == true

    /**
     * Sends [text] for the host to type as keysyms. It goes over the WebSocket
     * and keys over UDP, so it is sent from the input sender thread, after
     * every input queued before it, and input queued after it waits until it
     * is written and a little longer ([UdpTransport.sendInOrder]).
     */
    fun typeText(text: String) {
        val t = transport.value ?: return
        val control = link?.control ?: return
        val payload = ProtocolJson.encodeToJsonElement(TypeText.serializer(), TypeText(text))
        t.sendInOrder {
            control.send(MsgType.TYPE, payload)
            control.awaitWritten(TEXT_WRITE_WAIT_MS)
        }
    }

    /** Asks the host to start an app. */
    fun launch(app: AppEntry) =
        send(MsgType.LAUNCH, ProtocolJson.encodeToJsonElement(Launch.serializer(), Launch(app.id, app.exec)))

    /** Sends text to the host clipboard. */
    fun pushClipboard(text: String) =
        send(MsgType.CLIPBOARD, ProtocolJson.encodeToJsonElement(ClipboardText.serializer(), ClipboardText(text)))

    /**
     * Sends a PNG to the host clipboard, its parts in order, each once the
     * WebSocket's queue is empty ([ImagePacer]): text to type sent meanwhile
     * then waits behind at most one part, not the whole image. Returns false,
     * sending nothing, while an earlier image is still going out, so the
     * parts of two images never interleave. The caller checks
     * [hostImageLimit] first and calls this off the main thread, since
     * encoding a large image and pacing its parts take a while.
     */
    fun pushClipboardImage(png: ByteArray): Boolean {
        val parts = ClipboardImages.parts(png).map { ProtocolJson.encodeToJsonElement(ClipboardText.serializer(), it) }
        // Between reconnect attempts nothing goes out, as with text.
        val control = link?.control ?: return true
        if (!imageGoing.compareAndSet(false, true)) return false
        try {
            val pacer = ImagePacer(queued = control::queued, open = { link?.control === control && !closing })
            if (!pacer.send(parts) { control.send(MsgType.CLIPBOARD, it) }) {
                Log.d(LOG_TAG, "clipboard image to the host given up: the connection changed or stalled")
            }
        } finally {
            imageGoing.set(false)
        }
        return true
    }

    private val imageGoing = java.util.concurrent.atomic.AtomicBoolean(false)

    /**
     * Asks the host to change the own screen's scale; the next session info
     * shows it applied, and a reconnect asks for it again.
     */
    fun setScale(scale: Double) {
        hellos.scale = scale
        send(MsgType.SCALE, ProtocolJson.encodeToJsonElement(ScaleChange.serializer(), ScaleChange(scale)))
    }

    /**
     * Sets how long the computer stays awake after this session; the next
     * session info shows it, and a reconnect asks for it again.
     */
    fun setKeepAwake(minutes: Int) {
        hellos.keepAwake = minutes
        send(MsgType.KEEP_AWAKE, ProtocolJson.encodeToJsonElement(KeepAwakeChange.serializer(), KeepAwakeChange(minutes)))
    }

    /**
     * Sets whether the desk locks when this session ends; the next session
     * info shows it, and a reconnect asks for it again.
     */
    fun setLockAfter(lock: Boolean) {
        hellos.lockAfter = lock
        send(MsgType.LOCK_AFTER, ProtocolJson.encodeToJsonElement(LockAfterChange.serializer(), LockAfterChange(lock)))
    }

    /**
     * Turns the desk's virtual microphone on or off. Turning it off stops
     * capturing at once; turning it on asks the host, and capture starts when
     * the session info reports the microphone. A reconnect asks again.
     */
    fun setMic(on: Boolean) {
        hellos.mic = on
        send(MsgType.MIC, ProtocolJson.encodeToJsonElement(MicChange.serializer(), MicChange(on)))
        updateMic()
    }

    /**
     * Asks the host to run the stream at most at [fps], the rate the panel
     * is held at, or with 0 to lift the cap. The host keeps its quality
     * ladder and reports the rate in the next session info; each new
     * connection of the session is told again once its session info arrives.
     */
    fun setMaxFps(fps: Int) {
        if (_maxFps.getAndUpdate { fps } == fps) return
        sendMaxFps(fps)
    }

    private fun sendMaxFps(fps: Int) = send(MsgType.MAX_FPS, ProtocolJson.encodeToJsonElement(MaxFps.serializer(), MaxFps(fps)))

    /** Tells the session whether the app is in the foreground, where alone it captures the microphone. */
    fun setForeground(fg: Boolean) {
        foreground = fg
        updateMic()
    }

    /**
     * Asks the host to make the own screen GNOME's primary monitor, or to give
     * the primary back to the desk; the next session info shows it applied,
     * and a reconnect asks for it again.
     */
    fun setPrimary(primary: Boolean) {
        hellos.primary = primary
        send(MsgType.PRIMARY, ProtocolJson.encodeToJsonElement(PrimaryChange.serializer(), PrimaryChange(primary)))
    }

    /**
     * Asks the host to turn the desk's monitors off, so every window moves to
     * the own screen, or on again; the next session info shows it applied,
     * and a reconnect asks for it again.
     */
    fun setDeskOff(off: Boolean) {
        hellos.deskOff = off
        send(MsgType.DESK, ProtocolJson.encodeToJsonElement(DeskChange.serializer(), DeskChange(off)))
    }

    /**
     * Locks the computer so that whoever is at the desk can unlock it there
     * and use it beside the tablet's screen; the session pauses until then.
     */
    fun useDesk() = send(MsgType.USE_DESK, JsonObject(emptyMap()))

    /**
     * Unlocks the computer from the tablet while the session is paused; the
     * session goes on as before the lock, with the desk's monitors dark.
     */
    fun unlock() = send(MsgType.UNLOCK, JsonObject(emptyMap()))

    /** Asks the host for its clipboard. */
    fun requestClipboard() = send(MsgType.CLIPBOARD_REQUEST, JsonObject(emptyMap()))

    /** The stream view now has [size]; a reconnect asks for it. */
    fun setViewSize(size: StreamSize) {
        hellos.size = size
    }

    /**
     * Asks the host for the own screen at [size], the stream view's new size;
     * the host starts the screen again at that size and resends the session
     * info, and a reconnect asks for it too.
     */
    fun resize(size: StreamSize) {
        hellos.size = size
        send(MsgType.RESIZE, ProtocolJson.encodeToJsonElement(Resize.serializer(), Resize(size.width, size.height)))
    }

    /**
     * Asks a mirroring session to show the host's monitor on [connector]; the
     * next session info shows it, and a reconnect starts on it.
     */
    fun mirror(connector: String) {
        hellos.monitor = connector
        send(MsgType.MIRROR, ProtocolJson.encodeToJsonElement(MirrorChange.serializer(), MirrorChange(connector)))
    }

    private fun send(type: String, payload: kotlinx.serialization.json.JsonElement) {
        link?.control?.send(type, payload)
    }

    /**
     * Another device took the session over: the session ends with [message]
     * and does not reconnect when the host then closes the connection, which
     * would take the desk back from that device.
     */
    private fun endTakenOver(message: String) {
        closing = true
        reconnectJob?.cancel()
        fail(message)
    }

    private fun fail(message: String) {
        Log.w(LOG_TAG, "session failed: $message")
        // A pending reconnect attempt ends the retry loop with this failure.
        attempt?.cancel()
        _state.value = State.Failed(message)
        stopMedia()
    }

    @Synchronized
    private fun stopMedia() {
        decoder.getAndSet(null)?.release()
        renderer.getAndSet(null)?.release()
        transport.getAndSet(null)?.let {
            receivedBefore = it.stats.value.receivedBytes
            it.close()
        }
        audioPlayer?.release()
        audioPlayer = null
        micCapture?.stop()
        micCapture = null
    }

    /** Disconnects; the host restores the desktop. */
    fun close() {
        closing = true
        reconnectJob?.cancel()
        synchronized(this) {
            link?.control?.close()
            closeRetired()
        }
        stopMedia()
        if (_state.value !is State.Failed) _state.value = State.Closed
        scope.cancel()
    }

    private fun <T> MutableStateFlow<T?>.getAndSet(v: T?): T? {
        val old = value
        value = v
        return old
    }

    companion object {
        /** The longest the input sender waits for OkHttp to write text to the socket. */
        private const val TEXT_WRITE_WAIT_MS = 100L

        private const val TILE_STATS_MS = 1000L

        /** How long a decoder whose hardware is taken waits before it tries again. */
        private const val BUSY_RETRY_MS = 1000L

        /** Waits before each reconnect attempt: about a minute in all. */
        private val RECONNECT_DELAYS_MS = listOf(500L, 1000L, 2000L, 3000L, 5000L, 5000L, 8000L, 10000L, 10000L, 15000L)
    }
}

/**
 * Exact tiles for the stats: how many are [drawn] over the video, and on how
 * many frames this session hid them because the frame's invalidation had not
 * arrived ([hiddenFrames]), which shows as a flicker.
 */
data class ExactTileStats(val drawn: Int, val hiddenFrames: Int)

/**
 * Builds the hello of each connection attempt. The HUD changes the quality,
 * codec, screen, the own screen's scale, keep awake, the mirrored monitor,
 * the microphone, Primary screen and Desk screens off during a session, and
 * the tablet may have rotated; a reconnect's hello must ask for those, not
 * for the values the session started with, or the host goes back to the old
 * ones.
 */
internal class HelloBuilder(
    codec: String,
    preset: StreamPreset,
    audio: Boolean,
    screen: String,
    scale: Double,
    keepAwake: Int,
    lockAfter: Boolean = false,
    size: StreamSize? = null,
    monitor: String? = null,
    mic: Boolean = false,
    tiles: Boolean = false,
    primary: Boolean? = null,
    deskOff: Boolean? = null,
) {
    @Volatile var codec: String = codec

    @Volatile var preset: StreamPreset = preset

    /** Whether to ask for the desktop's sound, which the host then moves off the desk's speakers. */
    @Volatile var audio: Boolean = audio

    /** What to show: a [ScreenMode] value. */
    @Volatile var screen: String = screen

    @Volatile var primary: Boolean? = primary

    @Volatile var deskOff: Boolean? = deskOff

    @Volatile var scale: Double = scale

    @Volatile var keepAwake: Int = keepAwake

    @Volatile var lockAfter: Boolean = lockAfter

    /** The stream view's size, which the stream and own screen take; the preset's until the view has one. */
    @Volatile var size: StreamSize? = size

    /** The monitor a mirroring session shows, as last chosen; null lets the host choose. */
    @Volatile var monitor: String? = monitor

    @Volatile var mic: Boolean = mic

    /** Whether to ask for exact tiles; off once the session draws directly. */
    @Volatile var tiles: Boolean = tiles

    /** The hello to send, starting auto quality at [start] when known. */
    fun build(start: LevelInfo?): Hello {
        val p = preset
        val s = size ?: StreamSize(p.width, p.height)
        return Hello(
            codec, s.width, s.height, p.fps, p.qp,
            auto = p.auto, start = start.takeIf { p.auto }, fixed = p.fixed,
            audio = audio, screen = screen, scale = scale,
            keepAwake = keepAwake, lockAfter = lockAfter, monitor = monitor, mic = mic, tiles = tiles, tilesUdp = tiles,
            clipboardImages = ClipboardImages.DEFAULT_LIMIT, pointer = true, primary = primary, deskOff = deskOff,
        )
    }
}

/**
 * Picks the address a reconnect uses from /health answers as they arrive: the
 * first that answers, unless UDP failed there earlier in the session ([avoid]);
 * such an address is used only when no other answers ([last]).
 */
internal class AddressChoice<T>(private val avoid: Set<String>) {
    private var fallback: T? = null

    /** Takes [addr]'s answer [r]; returns it when it settles the choice at once. */
    @Synchronized
    fun answered(addr: String, r: T): T? {
        if (addr !in avoid) return r
        if (fallback == null) fallback = r
        return null
    }

    /** The answer to use once every address has answered or failed: an avoided one, or null. */
    @Synchronized
    fun last(): T? = fallback
}
