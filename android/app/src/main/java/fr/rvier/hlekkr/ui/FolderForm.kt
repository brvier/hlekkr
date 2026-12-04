package fr.rvier.hlekkr.ui

import android.os.Environment
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.text.Normalizer
import kotlin.random.Random

/** Where a folder goes by default: at the root of the shared storage. */
private fun defaultPath(label: String): String =
    File(Environment.getExternalStorageDirectory(), label.replace('/', '_').trim().ifEmpty { "Dossier" }).path

/** A folder ID from its name (config.ValidFolderID), unique enough to share. */
private fun newID(label: String): String {
    val ascii = Normalizer.normalize(label, Normalizer.Form.NFD).replace(Regex("\\p{M}"), "")
    val slug = ascii.lowercase().replace(Regex("[^a-z0-9]+"), "-").trim('-').take(40).ifEmpty { "dossier" }
    val tail = (1..5).map { "abcdefghijklmnopqrstuvwxyz0123456789"[Random.nextInt(36)] }.joinToString("")
    return "$slug-$tail"
}

/**
 * Accepts a folder offered by another device ([offered]: its ID) or creates
 * a new one to share. [onDone] gets the folder's ID, or null if cancelled.
 */
@Composable
fun FolderForm(core: Core, offered: String?, onDone: (String?) -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    val status = polled(every = 5000) { JSONObject(core.api("GET", "/status")) }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    val offer = status?.optJSONArray("offered")?.objects()?.firstOrNull { it.optString("id") == offered }
    var label by remember { mutableStateOf("") }
    var path by remember { mutableStateOf("") }
    var type by remember { mutableStateOf("sendreceive") }
    var chosen by remember { mutableStateOf(setOf<String>()) }
    var wifiOnly by remember { mutableStateOf(false) }
    var maxSize by remember { mutableLongStateOf(DEFAULT_MOBILE_MAX) }
    var error by remember { mutableStateOf<String?>(null) }
    LaunchedEffect(offer != null) {
        if (offer != null && path.isEmpty()) path = defaultPath(offer.optString("label").ifEmpty { offer.optString("id") })
    }
    Column(
        Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        OutlinedButton(onClick = { onDone(null) }) { Text(stringResource(R.string.cancel)) }
        if (offered != null) {
            if (offer == null) {
                Text(stringResource(R.string.loading))
                return@Column
            }
            val by = devices?.firstOrNull { it.optString("id") == offer.optString("device") }?.optString("name")
                ?: stringResource(R.string.unknown_device)
            Text(stringResource(R.string.folder_accept_title, offer.optString("label").ifEmpty { offered }),
                style = MaterialTheme.typography.headlineSmall)
            Text(stringResource(R.string.folder_accept_text, by), style = MaterialTheme.typography.bodySmall)
        } else {
            Text(stringResource(R.string.folder_new), style = MaterialTheme.typography.headlineSmall)
            OutlinedTextField(label, {
                if (path.isEmpty() || path == defaultPath(label)) path = defaultPath(it)
                label = it
            }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.folder_label)) }, singleLine = true)
        }
        OutlinedTextField(path, { path = it }, Modifier.fillMaxWidth(),
            label = { Text(stringResource(R.string.folder_path)) }, singleLine = true)
        Section(stringResource(R.string.folder_type)) {
            Choices(listOf(
                "sendreceive" to stringResource(R.string.folder_type_sendreceive),
                "receiveonly" to stringResource(R.string.folder_type_receiveonly),
                "sendonly" to stringResource(R.string.folder_type_sendonly),
            ), type) { type = it }
        }
        if (offered == null) {
            Section(stringResource(R.string.folder_devices)) {
                devices.orEmpty().forEach { d ->
                    val id = d.optString("id")
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Checkbox(checked = id in chosen, onCheckedChange = { chosen = if (it) chosen + id else chosen - id })
                        Text("${d.optString("name")} (${label("trust_", d.optString("trust"))})")
                    }
                }
            }
        }
        Section(stringResource(R.string.network_title)) {
            NetworkPolicy(wifiOnly, maxSize) { w, m -> wifiOnly = w; maxSize = m }
        }
        val ready = path.isNotBlank() && (offered != null || (label.isNotBlank() && chosen.isNotEmpty()))
        Button(enabled = ready, onClick = {
            scope.launch {
                runCatching {
                    val id = offered ?: newID(label)
                    val body = JSONObject().put("id", id).put("path", path.trim()).put("type", type)
                        .put("network", if (wifiOnly) "wifi-only" else "any")
                        .put("mobileMaxFileSize", if (wifiOnly) 0 else maxSize)
                    if (offered == null) body.put("label", label.trim()).put("devices", JSONArray(chosen.toList()))
                    core.api("POST", "/folders", body)
                    withContext(Dispatchers.IO) { Scheduler.armAll(ctx, core) }
                    id
                }.onSuccess { onDone(it) }.onFailure { error = it.message }
            }
        }) { Text(stringResource(if (offered != null) R.string.accept else R.string.folder_create)) }
        ErrorText(error)
    }
}
