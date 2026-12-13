package cloud.spawnery.agent.paper

/** One registered listener of an event, in the server's order. */
class Heard(val plugin: String, val enabled: () -> Boolean, val call: () -> Unit)

/** [skip] names plugins exactly as their `plugin.yml` spells them. */
class SwitchReplay(private val own: String, private val skip: Set<String>, private val warn: (String, Throwable) -> Unit) {
    fun deliver(event: String, listeners: List<Heard>) {
        for (listener in listeners) {
            if (listener.plugin == own || listener.plugin in skip) continue
            try {
                if (listener.enabled()) listener.call()
            } catch (e: Throwable) {
                warn("spawnery: a listener of ${listener.plugin} failed on the $event replayed for a match switch", e)
            }
        }
    }

    companion object {
        const val ENV_SKIP = "SPAWNERY_SWITCH_SKIP_PLUGINS"

        fun skipFrom(env: String?): Set<String> =
            env?.split(',')?.map(String::trim)?.filter(String::isNotEmpty)?.toSet() ?: emptySet()
    }
}
