package io.nekohasekai.swipt.developer

import android.os.Build
import io.nekohasekai.libSwipt.LibSwipt
import io.nekohasekai.swipt.R
import io.nekohasekai.swipt.app.AlertState
import io.nekohasekai.swipt.app.ErrorAlert
import io.nekohasekai.swipt.app.SwiptApplication
import io.nekohasekai.swipt.core.Core
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import java.security.SecureRandom

object API {
    const val MCP_PATH = LibSwipt.APIMCPPath

    val ports = 1..65535

    enum class CloudflareMode { QuickTunnel, Tunnel }

    data class LocalNetwork(val isEnabled: Boolean, val port: Int, val authenticates: Boolean, val token: String, val hostname: String)

    data class CloudflareAccount(val credential: String, val name: String, val zone: String)

    data class Cloudflare(
        val isEnabled: Boolean,
        val mode: CloudflareMode,
        val path: String,
        val token: String,
        val account: CloudflareAccount?,
        val hostname: String,
        val runningHostname: String,
    ) {
        val isComplete: Boolean get() = mode == CloudflareMode.QuickTunnel || (account != null && hostname.isNotEmpty())

        val pathPrefix: String get() = if (path == "/") "" else path

        val publicHostname: String
            get() = when (mode) {
                CloudflareMode.QuickTunnel -> if (isEnabled) runningHostname else ""
                CloudflareMode.Tunnel -> hostname
            }
    }

    data class TailscaleStatus(val state: State, val loginName: String, val tailnet: String, val dnsName: String, val addresses: List<String>) {
        enum class State { Starting, Stopped, NeedsLogin, NeedsMachineAuth, Running }

        val isLoggedIn: Boolean get() = state == State.Stopped || state == State.NeedsMachineAuth || state == State.Running
    }

    data class Tailscale(val isEnabled: Boolean, val authenticates: Boolean, val token: String, val status: TailscaleStatus?)

    data class State(val localNetwork: LocalNetwork, val cloudflare: Cloudflare, val tailscale: Tailscale) {
        val isPublished: Boolean get() = localNetwork.isEnabled || cloudflare.isEnabled || tailscale.isEnabled
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    val state: StateFlow<State?> = combine(Core.settings, Core.publication, ::stateOf)
        .stateIn(scope, SharingStarted.Eagerly, null)

    val name: String
        get() = (Core.state.value as? Core.State.Running)?.deviceName ?: Build.MODEL

    val hostLabel: String
        get() = name.filter { it != '\'' && it != '’' }
            .map { if (it.code < 128 && it.isLetterOrDigit()) it else '-' }
            .joinToString("")
            .split('-')
            .filter { it.isNotEmpty() }
            .joinToString("-")
            .ifEmpty { Build.MODEL }

    fun start() {
        scope.launch {
            Core.publication.map { listOf(it.localNetworkError, it.cloudflareError, it.tailscaleError) }.distinctUntilChanged().collect { errors ->
                errors.filter(String::isNotEmpty).forEach(::failed)
            }
        }
    }

    private fun stateOf(settings: Core.Settings?, status: Core.Publication): State? {
        val stored = settings ?: return null
        return State(
            LocalNetwork(
                stored.localNetwork.enabled,
                stored.localNetwork.port,
                stored.localNetwork.authenticates,
                stored.localNetwork.token,
                status.localNetworkHostname,
            ),
            Cloudflare(
                isEnabled = stored.cloudflare.enabled,
                mode = if (stored.cloudflare.mode == LibSwipt.CloudflareModeTunnel) CloudflareMode.Tunnel else CloudflareMode.QuickTunnel,
                path = stored.cloudflare.path.ifEmpty { "/" },
                token = stored.cloudflare.token,
                account = stored.cloudflare.account?.let { CloudflareAccount(it.credential, it.name, it.zone) },
                hostname = stored.cloudflare.hostname,
                runningHostname = status.cloudflareHostname,
            ),
            Tailscale(
                isEnabled = stored.tailscale.enabled,
                authenticates = stored.tailscale.authenticates,
                token = stored.tailscale.token,
                status = status.tailscale?.let {
                    TailscaleStatus(
                        when (it.state) {
                            LibSwipt.TailscaleStateStopped -> TailscaleStatus.State.Stopped
                            LibSwipt.TailscaleStateNeedsLogin -> TailscaleStatus.State.NeedsLogin
                            LibSwipt.TailscaleStateNeedsMachineAuth -> TailscaleStatus.State.NeedsMachineAuth
                            LibSwipt.TailscaleStateRunning -> TailscaleStatus.State.Running
                            else -> TailscaleStatus.State.Starting
                        },
                        it.loginName,
                        it.tailnet,
                        it.dnsName,
                        it.addresses,
                    )
                },
            ),
        )
    }

    fun newToken(): String {
        val bytes = ByteArray(16)
        SecureRandom().nextBytes(bytes)
        return bytes.joinToString("") { "%02x".format(it) }
    }

    fun newPath(): String {
        val bytes = ByteArray(8)
        SecureRandom().nextBytes(bytes)
        return "/" + bytes.joinToString("") { "%02x".format(it) }
    }

    private fun change(transform: (Core.Settings) -> Core.Settings) {
        scope.launch {
            try {
                Core.updateSettings(transform)
            } catch (e: Exception) {
                ErrorAlert.report(SwiptApplication.application.getString(R.string.couldnt_save_settings), e)
            }
        }
    }

    fun setLocalNetworkEnabled(enabled: Boolean) = change { it.copy(localNetwork = it.localNetwork.copy(enabled = enabled)) }

    fun setPort(port: Int) {
        require(port in ports) { "invalid port $port" }
        change { it.copy(localNetwork = it.localNetwork.copy(port = port)) }
    }

    fun setLocalAuthenticates(authenticates: Boolean) = change { it.copy(localNetwork = it.localNetwork.copy(authenticates = authenticates)) }

    fun setLocalToken(token: String) = change { it.copy(localNetwork = it.localNetwork.copy(token = token)) }

    fun setCloudflareEnabled(enabled: Boolean) = change { it.copy(cloudflare = it.cloudflare.copy(enabled = enabled)) }

    fun setCloudflarePath(path: String) = change { it.copy(cloudflare = it.cloudflare.copy(path = path)) }

    fun setCloudflareToken(token: String) = change { it.copy(cloudflare = it.cloudflare.copy(token = token)) }

    fun setCloudflareTunnel(mode: CloudflareMode, account: CloudflareAccount?, hostname: String) = change {
        it.copy(
            cloudflare = it.cloudflare.copy(
                mode = if (mode == CloudflareMode.Tunnel) LibSwipt.CloudflareModeTunnel else LibSwipt.CloudflareModeQuickTunnel,
                account = account?.let { saved -> Core.CloudflareAccount(saved.credential, saved.name, saved.zone) },
                hostname = hostname,
            ),
        )
    }

    fun setTailscaleEnabled(enabled: Boolean) = change { it.copy(tailscale = it.tailscale.copy(enabled = enabled)) }

    fun setTailscaleAuthenticates(authenticates: Boolean) = change { it.copy(tailscale = it.tailscale.copy(authenticates = authenticates)) }

    fun setTailscaleToken(token: String) = change { it.copy(tailscale = it.tailscale.copy(token = token)) }

    suspend fun logInCloudflare(open: (String) -> Unit): CloudflareAccount {
        val login = LibSwipt.newCloudflareLogin()
        open(login.loginURL())
        val account = Core.runCancellable(login::cancel) { login.complete() }
        return CloudflareAccount(account.credential, account.accountName, account.zoneName)
    }

    suspend fun logInTailscale(open: (String) -> Unit) = Core.logInTailscale(open)

    suspend fun logOutTailscale() = Core.logOutTailscale()

    internal fun failed(message: String) {
        val application = SwiptApplication.application
        ErrorAlert.report(AlertState.failure(application.getString(R.string.developer_couldnt_publish), message))
    }
}
