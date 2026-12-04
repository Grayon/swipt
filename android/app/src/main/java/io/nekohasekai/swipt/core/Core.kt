package io.nekohasekai.swipt.core

import android.os.Binder
import android.util.Log
import io.nekohasekai.libSwipt.BoolIterator
import io.nekohasekai.libSwipt.Client
import io.nekohasekai.libSwipt.ClientDialer
import io.nekohasekai.libSwipt.ClientHandler
import io.nekohasekai.libSwipt.CoreSettings
import io.nekohasekai.libSwipt.InspectedSwiplet
import io.nekohasekai.libSwipt.InstalledSwiplet
import io.nekohasekai.libSwipt.InstalledSwipletIterator
import io.nekohasekai.libSwipt.InterfaceHandler
import io.nekohasekai.libSwipt.InterfaceSession
import io.nekohasekai.libSwipt.LibSwipt
import io.nekohasekai.libSwipt.LocalizedNameIterator
import io.nekohasekai.libSwipt.PublicationStatus
import io.nekohasekai.libSwipt.RepositorySwiplet
import io.nekohasekai.libSwipt.RepositorySwipletIterator
import io.nekohasekai.libSwipt.ServiceState
import io.nekohasekai.libSwipt.StringIterator
import io.nekohasekai.libSwipt.SwipletAction
import io.nekohasekai.libSwipt.SwipletActionIterator
import io.nekohasekai.libSwipt.SwipletInterface
import io.nekohasekai.swipt.R
import io.nekohasekai.swipt.app.AlertState
import io.nekohasekai.swipt.app.ErrorAlert
import io.nekohasekai.swipt.app.SwiptApplication
import io.nekohasekai.swipt.privilege.Privilege
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.takeWhile
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.job
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import java.io.IOException
import java.io.OutputStream

object Core {
    sealed interface State {
        data object Waiting : State

        data object Starting : State

        data class Running(val deviceName: String) : State

        data class Failed(val message: String) : State
    }

    data class Service(val enabled: Boolean, val status: String, val error: String?, val since: Long) {
        internal constructor(state: ServiceState) : this(
            state.enabled,
            state.status,
            state.error.ifEmpty { null },
            state.since,
        )
    }

    data class LocalNetworkSettings(val enabled: Boolean, val port: Int, val authenticates: Boolean, val token: String)

    data class CloudflareAccount(val credential: String, val name: String, val zone: String)

    data class CloudflareSettings(
        val enabled: Boolean,
        val mode: Int,
        val path: String,
        val token: String,
        val account: CloudflareAccount?,
        val hostname: String,
    )

    data class TailscaleSettings(val enabled: Boolean, val authenticates: Boolean, val token: String)

    data class Settings(
        val autoUnlock: Boolean,
        val unlockType: Int,
        val unlockPasscode: String,
        val localNetwork: LocalNetworkSettings,
        val cloudflare: CloudflareSettings,
        val tailscale: TailscaleSettings,
    )

    data class TailscaleNode(val state: Int, val loginName: String, val tailnet: String, val dnsName: String, val addresses: List<String>)

    data class Publication(
        val localNetwork: Boolean = false,
        val localNetworkHostname: String = "",
        val localNetworkError: String = "",
        val cloudflareHostname: String = "",
        val cloudflareError: String = "",
        val tailscale: TailscaleNode? = null,
        val tailscaleError: String = "",
    )

    class ActionException(val name: String, message: String) : Exception("$name: $message")

    private const val TAG = "Core"

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    private val _state = MutableStateFlow<State>(State.Waiting)
    val state: StateFlow<State> = _state.asStateFlow()

    private val _installed = MutableStateFlow<List<InstalledSwiplet>?>(null)
    val installed: StateFlow<List<InstalledSwiplet>?> = _installed.asStateFlow()

    private val _services = MutableStateFlow<Map<String, Service>>(emptyMap())
    val services: StateFlow<Map<String, Service>> = _services.asStateFlow()

    private val _settings = MutableStateFlow<Settings?>(null)
    val settings: StateFlow<Settings?> = _settings.asStateFlow()

    private val _publication = MutableStateFlow(Publication())
    val publication: StateFlow<Publication> = _publication.asStateFlow()

    private val actions = MutableStateFlow(0)
    private val importance = Binder()
    private val importanceAccess = Mutex()
    private var setupJob: Job? = null

    private val client: Client by lazy {
        LibSwipt.newClient(
            object : ClientDialer {
                override fun dial(): Int = Privilege.service.value?.connect()?.detachFd() ?: throw unavailable()

                override fun isAlive(): Boolean = Privilege.service.value?.asBinder()?.pingBinder() == true
            },
            object : ClientHandler {
                override fun onStarting() {
                    if (Privilege.service.value != null) disconnect(State.Starting)
                }

                override fun onRunning(deviceName: String, settings: CoreSettings) {
                    if (Privilege.service.value == null) return
                    _settings.value = settingsOf(settings)
                    _state.value = State.Running(deviceName)
                }

                override fun onFailed(message: String) {
                    if (Privilege.service.value != null) disconnect(State.Failed(message))
                }

                override fun onSwiplets(swiplets: InstalledSwipletIterator) {
                    _installed.value = swiplets.toList()
                }

                override fun onService(swiplet: String, service: ServiceState) {
                    _services.update { it + (swiplet to Service(service)) }
                }

                override fun onSettings(settings: CoreSettings) {
                    _settings.value = settingsOf(settings)
                }

                override fun onPublication(status: PublicationStatus) {
                    _publication.value = publicationOf(status)
                }

                override fun onRecordingFailure(message: String) {
                    val application = SwiptApplication.application
                    ErrorAlert.report(AlertState.failure(application.getString(R.string.recording_failed), message))
                }
            },
        )
    }

    fun start() {
        LibSwipt.setLogHandler({ level, message ->
            val priority = when (level) {
                LibSwipt.LogLevelError -> Log.ERROR
                LibSwipt.LogLevelWarn -> Log.WARN
                LibSwipt.LogLevelInfo -> Log.INFO
                else -> Log.DEBUG
            }
            Log.println(priority, "libswipt", message)
        }, LibSwipt.LogLevelDebug)
        scope.launch {
            combine(Privilege.service, actions.map { it > 0 }.distinctUntilChanged()) { _, _ -> }.collect { applyImportance() }
        }
        scope.launch {
            Privilege.service.collect { service ->
                if (service == null) {
                    client.disconnect()
                    disconnect(State.Waiting)
                } else {
                    disconnect(State.Starting)
                    client.connect()
                }
            }
        }
    }

    private fun disconnect(state: State) {
        _state.value = state
        _installed.value = null
        _services.value = emptyMap()
        _settings.value = null
        _publication.value = Publication()
    }

    private fun unavailable() = IOException("the device service isn't connected")

    private suspend fun applyImportance() = importanceAccess.withLock {
        val service = Privilege.service.value ?: return@withLock
        try {
            withContext(Dispatchers.IO) { service.setImportant(importance, actions.value > 0) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            Log.w(TAG, "set the importance of the app", e)
        }
    }

    suspend fun <T> runCancellable(cancel: () -> Unit, block: () -> T): T = withContext(Dispatchers.IO) {
        val handle = coroutineContext.job.invokeOnCompletion { if (it != null) cancel() }
        try {
            block()
        } finally {
            handle.dispose()
        }
    }

    suspend fun callAction(swiplet: String, action: String, input: String, value: (String) -> Unit = {}): String {
        actions.update { it + 1 }
        try {
            applyImportance()
            val call = client.newActionCall(swiplet, action, input) { value(it) }
            val result = runCancellable(call::cancel) { call.run() }
            if (result.hasError) throw ActionException(result.errorName, result.errorMessage)
            return result.output
        } finally {
            actions.update { it - 1 }
        }
    }

    suspend fun setServiceEnabled(swiplet: String, enabled: Boolean) {
        val state = withContext(Dispatchers.IO) { client.setServiceEnabled(swiplet, enabled) }
        _services.update { it + (swiplet to Service(state)) }
    }

    suspend fun updateSettings(transform: (Settings) -> Settings) {
        val current = settings.value ?: throw unavailable()
        val updated = withContext(Dispatchers.IO) { client.updateSettings(coreSettingsOf(transform(current))) }
        _settings.value = settingsOf(updated)
    }

    suspend fun cacheSize(): Long = withContext(Dispatchers.IO) { client.cacheSize() }

    suspend fun clearCaches() = withContext(Dispatchers.IO) { client.clearCaches() }

    suspend fun logInTailscale(open: (String) -> Unit) {
        val call = client.newTailscaleLogin { open(it) }
        runCancellable(call::cancel) { call.run() }
    }

    suspend fun logOutTailscale() = withContext(Dispatchers.IO) { client.logOutTailscale() }

    suspend fun swipletIcon(id: String): ByteArray = withContext(Dispatchers.IO) { client.swipletIcon(id) }

    suspend fun swipletInterface(id: String): SwipletInterface = withContext(Dispatchers.IO) { client.swipletInterface(id) }

    suspend fun readSwipletFile(id: String, root: String, path: String, output: OutputStream) = withContext(Dispatchers.IO) {
        client.readSwipletFile(id, root, path) { output.write(it) }
    }

    suspend fun exportSwiplet(id: String, destination: String) = withContext(Dispatchers.IO) { client.exportSwiplet(id, destination) }

    suspend fun removeSwiplet(id: String) = withContext(Dispatchers.IO) { client.removeSwiplet(id) }

    suspend fun clearSwipletData(id: String) = withContext(Dispatchers.IO) { client.clearSwipletData(id) }

    suspend fun swipletDataSize(id: String): Long = withContext(Dispatchers.IO) { client.swipletDataSize(id) }

    suspend fun checkCompatibility(requirements: List<Pair<Long, String>>): List<Boolean> = withContext(Dispatchers.IO) {
        val list = LibSwipt.newRequirementList()
        for ((level, platform) in requirements) {
            list.add(level, platform)
        }
        client.checkCompatibility(list).toList()
    }

    suspend fun inspectSwiplet(file: String): InspectedSwiplet = withContext(Dispatchers.IO) { client.inspectSwiplet(file) }

    suspend fun deploySwiplet(file: String): String = withContext(Dispatchers.IO) { client.deploySwiplet(file) }

    suspend fun writeLog(swiplet: String, level: Int, message: String) = withContext(Dispatchers.IO) {
        client.writeLog(swiplet, level, message)
    }

    fun openInterface(swiplet: String, handler: InterfaceHandler): InterfaceSession = client.openInterface(swiplet, handler)

    fun applySetup(preferredMode: Privilege.Mode?) {
        setupJob?.cancel()
        setupJob = scope.launch {
            withContext(Dispatchers.Main) {
                if (Privilege.state.value != Privilege.State.Connected) {
                    if (preferredMode != null && preferredMode != Privilege.mode.value) {
                        Privilege.setMode(preferredMode)
                    } else if (Privilege.state.value == Privilege.State.RootDenied || Privilege.state.value is Privilege.State.Exited) {
                        Privilege.reconnect()
                    }
                    var requestedShizuku = false
                    Privilege.state.takeWhile { it != Privilege.State.Connected }.collect { privilege ->
                        when (privilege) {
                            Privilege.State.ShizukuNotGranted -> if (!requestedShizuku) {
                                requestedShizuku = true
                                Privilege.requestShizukuPermission()
                            }
                            Privilege.State.ShizukuRoot -> Privilege.setMode(Privilege.Mode.Root)
                            else -> {}
                        }
                    }
                }
            }
            state.first { it is State.Running }
            try {
                withContext(Dispatchers.IO) { client.applySetup() }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                Log.w(TAG, "apply setup", e)
            }
        }
    }

    private fun settingsOf(settings: CoreSettings) = Settings(
        autoUnlock = settings.autoUnlock,
        unlockType = settings.unlockType,
        unlockPasscode = settings.unlockPasscode,
        localNetwork = LocalNetworkSettings(
            enabled = settings.localEnabled,
            port = settings.localPort,
            authenticates = settings.localAuthenticates,
            token = settings.localToken,
        ),
        cloudflare = CloudflareSettings(
            enabled = settings.cloudflareEnabled,
            mode = settings.cloudflareMode,
            path = settings.cloudflarePath,
            token = settings.cloudflareToken,
            account = if (settings.hasCloudflareAccount) {
                CloudflareAccount(settings.cloudflareCredential, settings.cloudflareAccountName, settings.cloudflareZoneName)
            } else {
                null
            },
            hostname = settings.cloudflareHostname,
        ),
        tailscale = TailscaleSettings(
            enabled = settings.tailscaleEnabled,
            authenticates = settings.tailscaleAuthenticates,
            token = settings.tailscaleToken,
        ),
    )

    private fun coreSettingsOf(settings: Settings) = CoreSettings().apply {
        autoUnlock = settings.autoUnlock
        unlockType = settings.unlockType
        unlockPasscode = settings.unlockPasscode
        localEnabled = settings.localNetwork.enabled
        localPort = settings.localNetwork.port
        localAuthenticates = settings.localNetwork.authenticates
        localToken = settings.localNetwork.token
        cloudflareEnabled = settings.cloudflare.enabled
        cloudflareMode = settings.cloudflare.mode
        cloudflarePath = settings.cloudflare.path
        cloudflareToken = settings.cloudflare.token
        val account = settings.cloudflare.account
        hasCloudflareAccount = account != null
        if (account != null) {
            cloudflareCredential = account.credential
            cloudflareAccountName = account.name
            cloudflareZoneName = account.zone
        }
        cloudflareHostname = settings.cloudflare.hostname
        tailscaleEnabled = settings.tailscale.enabled
        tailscaleAuthenticates = settings.tailscale.authenticates
        tailscaleToken = settings.tailscale.token
    }

    private fun publicationOf(status: PublicationStatus) = Publication(
        localNetwork = status.localNetwork,
        localNetworkHostname = status.localNetworkHostname,
        localNetworkError = status.localNetworkError,
        cloudflareHostname = status.cloudflareHostname,
        cloudflareError = status.cloudflareError,
        tailscale = status.tailscale?.let {
            TailscaleNode(it.state, it.loginName, it.tailnet, it.dnsName, it.addresses.toList())
        },
        tailscaleError = status.tailscaleError,
    )
}

internal fun StringIterator?.toList(): List<String> {
    if (this == null) return emptyList()
    return buildList(len()) { while (hasNext()) add(next()) }
}

internal fun BoolIterator?.toList(): List<Boolean> {
    if (this == null) return emptyList()
    return buildList(len()) { while (hasNext()) add(next()) }
}

internal fun InstalledSwipletIterator?.toList(): List<InstalledSwiplet> {
    if (this == null) return emptyList()
    return buildList(len()) { while (hasNext()) add(next()) }
}

internal fun SwipletActionIterator?.toList(): List<SwipletAction> {
    if (this == null) return emptyList()
    return buildList(len()) { while (hasNext()) add(next()) }
}

internal fun RepositorySwipletIterator?.toList(): List<RepositorySwiplet> {
    if (this == null) return emptyList()
    return buildList(len()) { while (hasNext()) add(next()) }
}

internal fun LocalizedNameIterator?.toMap(): Map<String, String> {
    if (this == null) return emptyMap()
    return buildMap(len()) {
        while (hasNext()) {
            val entry = next()
            put(entry.language, entry.name)
        }
    }
}
