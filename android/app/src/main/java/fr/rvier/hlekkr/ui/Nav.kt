package fr.rvier.hlekkr.ui

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue

/**
 * One screen above the home screen, and what it holds while it is open. Its
 * route is a plain string: "folder/ID", "device/ID", "devices", "settings",
 * "accept/ID", "new-folder", "camera", "add-device", "scan", "join",
 * "show-code", "sheet", "restore", "licenses", "intro".
 */
class Screen(val id: Int, val route: String, @PublishedApi internal var held: Any? = null) {
    val name = route.substringBefore('/')
    val arg = route.substringAfter('/', "")

    /** A form's action is under way: its button waits. */
    var busy by mutableStateOf(false)

    /** Why a form's last action failed, shown next to its button. */
    var error by mutableStateOf<String?>(null)

    /**
     * What this screen keeps through a rotation and Android must not write to
     * the disk with the rest: a pairing code, a recovery sheet. An
     * AutoCloseable is closed when the screen is left, and only then.
     */
    inline fun <reified T : Any> hold(make: () -> T): T = held as? T ?: make().also { held = it }

    fun left() {
        (held as? AutoCloseable)?.close()
    }
}

/**
 * The screens open above the home screen. The stack outlives the activity
 * (see [Session]); [save] and [restore] carry it over the end of the process.
 */
class Nav {
    /** What is under the stack. */
    val home = Screen(0, "")
    var stack by mutableStateOf(emptyList<Screen>())
        private set
    val top: Screen get() = stack.lastOrNull() ?: home

    /** Told of each screen that is left. */
    var onLeft: (Screen) -> Unit = {}
    private var last = 0

    fun isOpen(screen: Screen) = screen === home || screen in stack
    fun open(route: String, held: Any? = null) = show(stack + Screen(++last, route, held))
    fun back() = show(stack.dropLast(1))

    /** Puts another screen in the place of [screen]: a step that should not come back on Back. */
    fun replace(screen: Screen, route: String, held: Any? = null) =
        show(stack.map { if (it === screen) Screen(++last, route, held) else it })

    /** Closes [screen], even with another one above it. */
    fun leave(screen: Screen) = show(stack - screen)

    /** Back to the home screen. */
    fun goHome() = show(emptyList())

    private fun show(screens: List<Screen>) {
        val left = stack - screens.toSet()
        stack = screens
        left.forEach { it.left(); onLeft(it) }
    }

    /** A screen that joins a group is not saved: it is nothing without its code. */
    fun save(): ArrayList<String> =
        ArrayList(listOf("$last") + stack.filter { it.route != "join" }.map { "${it.id} ${it.route}" })

    fun restore(saved: List<String>) {
        if (last > 0) return // outlived the activity
        last = saved.first().toInt()
        stack = saved.drop(1).map { Screen(it.substringBefore(' ').toInt(), it.substringAfter(' ')) }
    }
}
