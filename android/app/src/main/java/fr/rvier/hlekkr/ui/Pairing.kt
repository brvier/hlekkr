package fr.rvier.hlekkr.ui

import android.Manifest
import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject

/**
 * Pairing (SPEC.md §5): join a group by scanning or pasting a code (or by
 * opening a pairing link), or invite a device by showing a code.
 */
@Composable
fun PairingScreen(core: Core, link: String?, onDone: () -> Unit) {
    val scope = rememberCoroutineScope()
    var text by remember(link) { mutableStateOf(link ?: "") }
    var result by remember { mutableStateOf<String?>(null) }
    var error by remember { mutableStateOf<String?>(null) }
    var offer by remember { mutableStateOf<JSONObject?>(null) }
    var trust by remember { mutableStateOf("trusted") }
    var shared by remember { mutableStateOf(setOf<String>()) }
    val folders = polled(every = 5000) { JSONArray(core.api("GET", "/folders")).objects() }
    val join: (String) -> Unit = { payload ->
        scope.launch {
            error = null
            runCatching { JSONObject(core.api("POST", "/pairing/use", JSONObject().put("payload", payload.trim()))) }
                .onSuccess { r -> result = r.optString("name").ifEmpty { r.optString("device").take(7) } }
                .onFailure { error = it.message }
        }
    }
    Column(
        Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        OutlinedButton(onClick = {
            if (offer != null) scope.launch {
                try {
                    core.api("DELETE", "/pairing")
                } catch (_: Exception) {
                    // the code expires by itself
                }
            }
            onDone()
        }) { Text(stringResource(R.string.back)) }
        Section(stringResource(R.string.pair_join)) {
            Text(stringResource(R.string.pair_join_text), style = MaterialTheme.typography.bodySmall)
            ScanButton { join(it) }
            OutlinedTextField(text, { text = it }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.pair_paste)) })
            Button(enabled = text.isNotBlank(), onClick = { join(text) }) { Text(stringResource(R.string.pair_use)) }
            result?.let { Text(stringResource(R.string.pair_done, it), color = MaterialTheme.colorScheme.primary) }
        }
        Section(stringResource(R.string.pair_invite)) {
            listOf("trusted", "untrusted").forEach { t ->
                Row(verticalAlignment = Alignment.CenterVertically) {
                    RadioButton(selected = trust == t, onClick = { trust = t })
                    Text(label("trust_", t))
                }
            }
            folders.orEmpty().filter { it.optString("type") != "vault" }.forEach { f ->
                val id = f.optString("id")
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(checked = id in shared, onCheckedChange = { shared = if (it) shared + id else shared - id })
                    Text(f.optString("label").ifEmpty { id })
                }
            }
            Button(onClick = {
                scope.launch {
                    error = null
                    runCatching {
                        JSONObject(core.api("POST", "/pairing", JSONObject().put("kind", "pair").put("trust", trust)
                            .put("folders", JSONArray(shared.toList()))))
                    }.onSuccess { offer = it }.onFailure { error = it.message }
                }
            }) { Text(stringResource(R.string.pair_show)) }
            offer?.let { o ->
                o.optJSONObject("qr")?.optJSONArray("rows")?.let { QrCode(it, Modifier.fillMaxWidth()) }
                SelectionContainer {
                    Text(o.optString("payload"), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
                }
                ago(o.optString("expires"))?.let { Text(stringResource(R.string.pair_expires, it)) }
            }
        }
        ErrorText(error)
    }
}

/** Asks for the camera if needed, then scans one QR code. */
@Composable
fun ScanButton(onText: (String) -> Unit) {
    val ctx = LocalContext.current
    var scanning by remember { mutableStateOf(false) }
    val permission = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { scanning = it }
    if (scanning) {
        QrScanner({ scanning = false; onText(it) }, Modifier.fillMaxWidth())
        OutlinedButton(onClick = { scanning = false }) { Text(stringResource(R.string.cancel)) }
    } else {
        Button(onClick = {
            if (ContextCompat.checkSelfPermission(ctx, Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) {
                scanning = true
            } else {
                permission.launch(Manifest.permission.CAMERA)
            }
        }) { Text(stringResource(R.string.scan)) }
    }
}
