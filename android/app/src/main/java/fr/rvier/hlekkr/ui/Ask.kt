package fr.rvier.hlekkr.ui

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.provider.Settings
import androidx.activity.compose.LocalActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.core.net.toUri

/** The system's settings of this app: always there, with everything it may be granted. */
fun appSettings(ctx: Context) = Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, "package:${ctx.packageName}".toUri())

/** Opens the first of these system screens the phone has, or else this app's settings. */
fun Context.openFirst(vararg screens: Intent) {
    for (screen in screens.toList() + appSettings(this)) {
        try {
            return startActivity(screen)
        } catch (_: ActivityNotFoundException) {
            // not on this phone
        } catch (_: SecurityException) {
            // there, but closed to other apps
        }
    }
}

/**
 * Asks for a permission. After two refusals Android answers no by itself,
 * without showing its question: [settings] then opens instead, except when
 * asking was not the person's own tap (the argument is false).
 */
@Composable
fun rememberAsk(permission: String, vararg settings: Intent): (tapped: Boolean) -> Unit {
    val activity = LocalActivity.current
    // Whether Android would advise to explain the request: true once it was
    // refused, false again when it is no longer shown.
    val advised = { activity?.shouldShowRequestPermissionRationale(permission) == true }
    var before by rememberSaveable { mutableStateOf(false) }
    var own by rememberSaveable { mutableStateOf(false) }
    val request = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        if (!granted && own && !before && !advised()) activity?.openFirst(*settings)
    }
    return { tapped ->
        before = advised()
        own = tapped
        request.launch(permission)
    }
}
