package fr.rvier.hlekkr

import android.content.Intent
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope

import fr.rvier.hlekkr.core.mobile.Core
import fr.rvier.hlekkr.ui.DevicesScreen
import fr.rvier.hlekkr.ui.FolderForm
import fr.rvier.hlekkr.ui.FolderScreen
import fr.rvier.hlekkr.ui.FoldersScreen
import fr.rvier.hlekkr.ui.LicensesScreen
import fr.rvier.hlekkr.ui.PairingScreen
import fr.rvier.hlekkr.ui.SettingsScreen
import fr.rvier.hlekkr.ui.StatusScreen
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
                when {
                    c != null -> Root(c, link)
                    else -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        Text(startError.value ?: stringResource(R.string.loading))
                    }
                }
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

@Composable
fun AppTheme(content: @Composable () -> Unit) {
    val dark = isSystemInDarkTheme()
    val ctx = LocalContext.current
    val scheme = when {
        Build.VERSION.SDK_INT >= 31 && dark -> dynamicDarkColorScheme(ctx)
        Build.VERSION.SDK_INT >= 31 -> dynamicLightColorScheme(ctx)
        dark -> darkColorScheme()
        else -> lightColorScheme()
    }
    MaterialTheme(colorScheme = scheme, content = content)
}

private enum class Tab(val glyph: String, val label: Int) {
    STATUS("●", R.string.tab_status),
    FOLDERS("▤", R.string.tab_folders),
    DEVICES("⇄", R.string.tab_devices),
    SETTINGS("⚙", R.string.tab_settings),
}

@Composable
private fun Root(core: Core, link: MutableState<String?>) {
    var tab by rememberSaveable { mutableStateOf(Tab.STATUS) }
    var folder by rememberSaveable { mutableStateOf<String?>(null) }
    var pairing by rememberSaveable { mutableStateOf(false) }
    // A folder form: "" for a new folder, else the ID of an offered one.
    var form by rememberSaveable { mutableStateOf<String?>(null) }
    var licenses by rememberSaveable { mutableStateOf(false) }
    val payload = link.value
    BackHandler(enabled = folder != null || pairing || payload != null || form != null || licenses) {
        when {
            payload != null -> link.value = null
            pairing -> pairing = false
            form != null -> form = null
            licenses -> licenses = false
            else -> folder = null
        }
    }
    Scaffold(bottomBar = {
        NavigationBar {
            Tab.entries.forEach { t ->
                NavigationBarItem(
                    selected = tab == t && folder == null && !pairing && payload == null && form == null && !licenses,
                    onClick = { tab = t; folder = null; pairing = false; form = null; licenses = false; link.value = null },
                    icon = { Text(t.glyph) },
                    label = { Text(stringResource(t.label)) },
                )
            }
        }
    }) { padding ->
        Box(Modifier.padding(padding).fillMaxSize()) {
            when {
                payload != null || pairing -> PairingScreen(core, payload) { pairing = false; link.value = null }
                form != null -> FolderForm(core, form!!.ifEmpty { null }) { id -> form = null; if (id != null) folder = id }
                folder != null -> FolderScreen(core, folder!!) { folder = null }
                licenses -> LicensesScreen { licenses = false }
                tab == Tab.STATUS -> StatusScreen(core, onPair = { pairing = true }, onOpenFolder = { folder = it }, onAccept = { form = it })
                tab == Tab.FOLDERS -> FoldersScreen(core, onOpen = { folder = it }, onNew = { form = "" }, onAccept = { form = it })
                tab == Tab.DEVICES -> DevicesScreen(core, onPair = { pairing = true })
                else -> SettingsScreen(core, onLicenses = { licenses = true })
            }
        }
    }
}
