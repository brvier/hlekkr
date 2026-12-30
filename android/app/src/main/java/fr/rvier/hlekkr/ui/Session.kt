package fr.rvier.hlekkr.ui

import android.app.Application
import android.util.Log
import androidx.compose.material3.SnackbarDuration
import androidx.compose.material3.SnackbarHostState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.TAG
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * What outlives the activity, which Android makes anew at each rotation and
 * change of theme: the screens open, with what they hold, and the message
 * shown. What is typed in a form is saved by Android instead
 * (rememberSaveable), and comes back even after the end of the process.
 */
class Session(private val app: Application) : AndroidViewModel(app) {
    val nav = Nav()
    val snackbar = SnackbarHostState()

    /** Bumped by each action: the screens read again at once what they show. */
    var acted by mutableIntStateOf(0)

    /** The link being read, if the app was opened by one. */
    var following: Job? = null
        private set

    /** A short message at the bottom of the screen, replacing the previous one. One that [stays] is closed by hand. */
    fun say(text: String, stays: Boolean = false) {
        viewModelScope.launch {
            snackbar.currentSnackbarData?.dismiss()
            snackbar.showSnackbar(text, withDismissAction = stays,
                duration = if (stays) SnackbarDuration.Indefinite else SnackbarDuration.Short)
        }
    }

    /**
     * A pairing link opened from elsewhere gets its own screen, which asks
     * first. Any app can send one: what is not a code opens nothing, and a
     * second code takes the place of the first.
     */
    fun follow(link: String) {
        following = viewModelScope.launch {
            val code = withContext(Dispatchers.Default) { pairingCode(link) }
            if (code == null) return@launch say(app.getString(R.string.err_payload))
            nav.stack.filter { it.route == "join" }.forEach(nav::leave)
            nav.open("join", Join(code))
        }
    }

    override fun onCleared() = nav.goHome()
}

/**
 * Where what the person asks for is done. Neither leaving the screen nor
 * turning the phone takes it back: the core has already started.
 */
val actions = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

/**
 * What [block] returned or threw. The end of a screen is not a failure:
 * unlike runCatching, it lets the cancellation through.
 */
suspend fun <T> attempt(block: suspend () -> T): Result<T> =
    try {
        Result.success(block())
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Log.d(TAG, "failed: ${e.message}")
        Result.failure(e)
    }
