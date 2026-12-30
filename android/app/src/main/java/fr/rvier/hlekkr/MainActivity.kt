package fr.rvier.hlekkr

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.getValue
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope

import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.ui.AddDeviceScreen
import fr.rvier.hlekkr.ui.AppTheme
import fr.rvier.hlekkr.ui.CameraSetupScreen
import fr.rvier.hlekkr.ui.Chrome
import fr.rvier.hlekkr.ui.DevicesScreen
import fr.rvier.hlekkr.ui.FolderForm
import fr.rvier.hlekkr.ui.DeviceScreen
import fr.rvier.hlekkr.ui.FolderScreen
import fr.rvier.hlekkr.ui.HomeScreen
import fr.rvier.hlekkr.ui.Intro
import fr.rvier.hlekkr.ui.IntroScreen
import fr.rvier.hlekkr.ui.JoinScreen
import fr.rvier.hlekkr.ui.LicensesScreen
import fr.rvier.hlekkr.ui.LocalChrome
import fr.rvier.hlekkr.ui.RecoverySheetScreen
import fr.rvier.hlekkr.ui.RestoreScreen
import fr.rvier.hlekkr.ui.ScanScreen
import fr.rvier.hlekkr.ui.Session
import fr.rvier.hlekkr.ui.SettingsScreen
import fr.rvier.hlekkr.ui.ShowCodeScreen
import fr.rvier.hlekkr.ui.attempt
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

class MainActivity : ComponentActivity() {
    private val session: Session by viewModels()
    private val core = mutableStateOf<Core?>(null)
    private val startError = mutableStateOf<String?>(null)
    private var discovery: LocalDiscovery? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        savedInstanceState?.getStringArrayList(SCREENS)?.let(session.nav::restore)
        // Android gives the same intent again to an activity it makes anew
        // or brings back from the recent apps: the link was read then.
        if (savedInstanceState == null && intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY == 0) follow(intent)
        start()
        setContent {
            AppTheme {
                val c = core.value
                if (c != null) Root(c, session) else Splash(startError.value, onRetry = ::start)
            }
        }
    }

    private fun start() {
        startError.value = null
        lifecycleScope.launch {
            attempt { withContext(Dispatchers.IO) { CoreHolder.get(this@MainActivity) } }.onSuccess { c ->
                core.value = c
                discovery = LocalDiscovery(this@MainActivity, c).also {
                    if (lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED)) it.start()
                }
                // Without its wakes the app still works while it is open.
                attempt {
                    withContext(Dispatchers.IO) {
                        Scheduler.armAll(this@MainActivity, c)
                        Connected.ensure(this@MainActivity)
                    }
                }.onFailure { session.say(getString(R.string.err_wakes, it.message ?: it.toString())) }
            }.onFailure { startError.value = it.message ?: it.toString() }
        }
    }

    /** Reads the pairing link the app was opened with, if any (scheme from core/brand). */
    private fun follow(intent: Intent) {
        intent.dataString?.let(session::follow)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        follow(intent)
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putStringArrayList(SCREENS, session.nav.save())
    }

    override fun onStart() {
        super.onStart()
        CoreHolder.foreground()
        discovery?.start()
    }

    override fun onStop() {
        discovery?.stop()
        super.onStop()
    }

    private companion object {
        const val SCREENS = "screens"
    }
}

/** While the core starts, or if it cannot. */
@Composable
private fun Splash(error: String?, onRetry: () -> Unit) {
    Surface(Modifier.fillMaxSize()) {
        Column(
            Modifier.fillMaxSize().padding(32.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp, Alignment.CenterVertically),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Image(painterResource(R.drawable.ic_launcher_foreground), null, Modifier.size(120.dp))
            Text(
                error ?: stringResource(R.string.loading),
                textAlign = TextAlign.Center,
                color = if (error != null) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (error != null) Button(onClick = onRetry) { Text(stringResource(R.string.retry)) }
        }
    }
}

@Composable
private fun Root(core: Core, session: Session) {
    val nav = session.nav
    val ctx = LocalContext.current
    // What each screen saves (rememberSaveable), kept under those above it
    // and forgotten with it.
    val saved = rememberSaveableStateHolder()
    SideEffect { nav.onLeft = { saved.removeState(it.id) } }

    // The first-use tour (D53), in place of the home screen. Null until the
    // core has said whether this is a first use: the home screen does not
    // show for an instant before it. Someone who arrives with a pairing link
    // is already being led: no tour in front of it.
    var tour by rememberSaveable { mutableStateOf<Boolean?>(null) }
    LaunchedEffect(Unit) {
        if (tour == null) {
            session.following?.join()
            tour = nav.stack.isEmpty() && Intro.due(ctx, core)
        }
    }
    BackHandler(enabled = nav.stack.isNotEmpty()) { nav.back() }

    val screen = nav.top
    saved.SaveableStateProvider(screen.id) {
        CompositionLocalProvider(LocalChrome provides remember { Chrome(session, screen) }) {
            when (screen.name) {
                "" -> when (tour) {
                    null -> Surface(Modifier.fillMaxSize()) {}
                    true -> IntroScreen(
                        first = true,
                        onClose = { Intro.markSeen(ctx); tour = false },
                        onAddDevice = { Intro.markSeen(ctx); tour = false; nav.open("add-device") },
                    )
                    else -> HomeScreen(core, nav)
                }
                "folder" -> FolderScreen(core, screen, nav)
                "device" -> DeviceScreen(core, screen, nav)
                "devices" -> DevicesScreen(core, nav)
                "settings" -> SettingsScreen(core, nav)
                "accept", "new-folder" -> FolderForm(core, screen, nav)
                "camera" -> CameraSetupScreen(core, screen, nav)
                "add-device" -> AddDeviceScreen(nav)
                "scan" -> ScanScreen(core, screen, nav)
                "join" -> JoinScreen(core, screen, nav)
                "show-code" -> ShowCodeScreen(core, screen, nav)
                "sheet" -> RecoverySheetScreen(core, screen, nav)
                "restore" -> RestoreScreen(core, screen, nav)
                "licenses" -> LicensesScreen(nav)
                "intro" -> IntroScreen(first = false, onClose = nav::back)
                else -> LaunchedEffect(Unit) { nav.goHome() }
            }
        }
    }
}
