package fr.rvier.hlekkr

import android.content.Intent
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.listSaver
import androidx.compose.runtime.saveable.rememberSaveable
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
import fr.rvier.hlekkr.ui.Nav
import fr.rvier.hlekkr.ui.RecoverySheetScreen
import fr.rvier.hlekkr.ui.RestoreScreen
import fr.rvier.hlekkr.ui.ScanScreen
import fr.rvier.hlekkr.ui.SettingsScreen
import fr.rvier.hlekkr.ui.ShowCodeScreen
import fr.rvier.hlekkr.ui.route
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

class MainActivity : ComponentActivity() {
    private val core = mutableStateOf<Core?>(null)
    private val startError = mutableStateOf<String?>(null)
    /** A pairing link opened from elsewhere (scheme from core/brand). */
    private val link = mutableStateOf<String?>(null)
    private var discovery: LocalDiscovery? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        link.value = intent?.dataString
        lifecycleScope.launch {
            runCatching {
                withContext(Dispatchers.IO) {
                    val c = CoreHolder.get(this@MainActivity)
                    Scheduler.armAll(this@MainActivity, c)
                    Connected.ensure(this@MainActivity)
                    c
                }
            }.onSuccess { c ->
                core.value = c
                discovery = LocalDiscovery(this@MainActivity, c).also {
                    if (lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED)) it.start()
                }
            }.onFailure { startError.value = it.message ?: it.toString() }
        }
        setContent {
            AppTheme {
                val c = core.value
                if (c != null) Root(c, link) else Splash(startError.value)
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        link.value = intent.dataString
    }

    override fun onStart() {
        super.onStart()
        discovery?.start()
    }

    override fun onStop() {
        discovery?.stop()
        super.onStop()
    }
}

/** While the core starts, or if it cannot. */
@Composable
private fun Splash(error: String?) {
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
        }
    }
}

private val stackSaver = listSaver<MutableState<List<String>>, String>(
    save = { it.value },
    restore = { mutableStateOf(it) },
)

@Composable
private fun Root(core: Core, link: MutableState<String?>) {
    val stack = rememberSaveable(saver = stackSaver) { mutableStateOf(emptyList()) }
    val nav = remember { Nav({ stack.value }, { stack.value = it }) }
    val scope = rememberCoroutineScope()
    val snackbar = remember { SnackbarHostState() }
    val ctx = LocalContext.current

    // The first-use tour (D53), in place of the home screen. Null until the
    // core has said whether this is a first use: the home screen does not
    // show for an instant before it. Someone who arrives with a pairing link
    // is already being led: no tour in front of it.
    val startedByLink = remember { !link.value.isNullOrBlank() }
    var tour by rememberSaveable { mutableStateOf<Boolean?>(null) }
    LaunchedEffect(Unit) {
        if (tour == null) tour = !startedByLink && Intro.due(ctx, core)
    }

    // A pairing link opened from elsewhere: its own screen, asking first.
    LaunchedEffect(link.value) {
        link.value?.let { if (it.isNotBlank()) nav.open("join/$it") }
        link.value = null
    }
    BackHandler(enabled = stack.value.isNotEmpty()) { nav.back() }

    val top = stack.value.lastOrNull()
    CompositionLocalProvider(LocalChrome provides Chrome(scope, snackbar)) {
        if (top == null) {
            when (tour) {
                null -> Surface(Modifier.fillMaxSize()) {}
                true -> IntroScreen(
                    first = true,
                    onClose = { Intro.markSeen(ctx); tour = false },
                    onAddDevice = { Intro.markSeen(ctx); tour = false; nav.open("add-device") },
                )
                else -> HomeScreen(core, nav)
            }
        } else {
            val (name, arg) = route(top)
            when (name) {
                "folder" -> FolderScreen(core, arg, nav)
                "device" -> DeviceScreen(core, arg, nav)
                "devices" -> DevicesScreen(core, nav)
                "settings" -> SettingsScreen(core, nav)
                "accept" -> FolderForm(core, arg, nav)
                "new-folder" -> FolderForm(core, null, nav)
                "camera" -> CameraSetupScreen(core, nav)
                "add-device" -> AddDeviceScreen(nav)
                "scan" -> ScanScreen(nav)
                "join" -> JoinScreen(core, arg, nav, start = false)
                "joining" -> JoinScreen(core, arg, nav, start = true)
                "show-code" -> ShowCodeScreen(core, nav)
                "sheet" -> RecoverySheetScreen(core, nav)
                "restore" -> RestoreScreen(core, nav)
                "licenses" -> LicensesScreen(nav)
                "intro" -> IntroScreen(first = false, onClose = nav::back)
                else -> LaunchedEffect(top) { nav.home() }
            }
        }
    }
}
