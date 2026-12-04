package io.nekohasekai.swipt.automation

import io.nekohasekai.libSwipt.InterfaceHandler
import io.nekohasekai.libSwipt.ServiceState
import io.nekohasekai.swipt.core.Core
import io.nekohasekai.swipt.core.toList
import io.nekohasekai.swipt.runtime.SwiptHostSession
import io.nekohasekai.swipt.runtime.SwiptHostWebResult

class SwipletSession(swiplet: String, event: (String, Map<String, Any?>) -> Unit) : SwiptHostSession {
    private val session = Core.openInterface(
        swiplet,
        object : InterfaceHandler {
            override fun onDatabaseChange(database: String, path: String, table: String, rowID: Long) {
                event(
                    "sqlite",
                    mapOf(
                        "databaseName" to database,
                        "databaseFilePath" to path,
                        "tableName" to table,
                        "rowId" to rowID.toDouble(),
                    ),
                )
            }

            override fun onService(service: ServiceState) {
                event(
                    "service",
                    mapOf(
                        "enabled" to service.enabled,
                        "status" to service.status,
                        "error" to service.error,
                        "since" to service.since.toDouble(),
                    ),
                )
            }
        },
    )

    override fun start(id: String, name: String, arguments: String, completion: (SwiptHostWebResult) -> Unit) {
        session.start(id, name, arguments) { value ->
            val result = when {
                value.failure.isNotEmpty() -> SwiptHostWebResult.Failure(value.failure)
                value.isData -> SwiptHostWebResult.Bytes(value.data ?: ByteArray(0))
                else -> SwiptHostWebResult.Json(value.json.ifEmpty { "null" })
            }
            completion(result)
        }
    }

    override fun cancel(id: String) = session.cancel(id)

    override fun put(data: ByteArray): String = session.put(data)

    override fun release(id: String, reason: String) = session.release(id, reason)

    override fun openFile(root: String, path: String): String = session.openFile(root, path)

    override fun compression(format: String, mode: String): List<String> = session.compression(format, mode).toList()

    override fun database(request: String): String = session.database(request)

    override fun close() = session.close()
}
