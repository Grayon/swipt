package io.nekohasekai.swipt.app

open class LocalizedException(override val message: String, cause: Throwable? = null) : Exception(message, cause)

val Throwable.localized: LocalizedException?
    get() = generateSequence(this, Throwable::cause).filterIsInstance<LocalizedException>().firstOrNull()

val Throwable.description: String
    get() = localized?.message ?: message ?: toString()
