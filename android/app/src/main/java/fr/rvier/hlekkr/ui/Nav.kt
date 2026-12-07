package fr.rvier.hlekkr.ui

/**
 * The screens above the home screen, as a stack of routes: "folder/ID",
 * "device/ID", "devices", "settings", "accept/ID", "new-folder", "camera",
 * "add-device", "scan", "join/PAYLOAD", "show-code", "sheet", "restore",
 * "licenses", "intro". Plain strings, so that the
 * stack survives a configuration change.
 */
class Nav(private val stack: () -> List<String>, private val set: (List<String>) -> Unit) {
    fun open(route: String) = set(stack() + route)
    fun back() = set(stack().dropLast(1))
    /** Replaces the current screen: a step that should not come back on Back. */
    fun replace(route: String) = set(stack().dropLast(1) + route)
    /** Back to the home screen. */
    fun home() = set(emptyList())
}

/** A route's name and argument: "folder/docs" → ("folder", "docs"). */
fun route(r: String): Pair<String, String> = r.substringBefore('/') to r.substringAfter('/', "")
