package fr.rvier.hlekkr.ui

import android.os.Environment
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

@Composable
fun StatusScreen(core: Core, onPair: () -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var error by remember { mutableStateOf<String?>(null) }
    val st = polled { JSONObject(core.api("GET", "/status")) }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item { Text(stringResource(R.string.app_name), style = MaterialTheme.typography.headlineSmall) }
        if (st == null) {
            item { Text(stringResource(R.string.loading)) }
            return@LazyColumn
        }
        item {
            Section(label("state_", st.optString("state"))) {
                Text(st.optString("name"))
                Text(stringResource(R.string.connected_devices, st.optInt("connected"), st.optInt("devices")))
                val net = st.optString("network")
                if (net.isNotEmpty()) Text(label("network_", net))
                Button(onClick = { Scheduler.syncNow(ctx) }) { Text(stringResource(R.string.sync_now)) }
            }
        }
        val problems = st.optJSONArray("problems")?.objects().orEmpty()
        items(problems) { p ->
            Section(label("problem_", p.optString("kind"))) {
                val place = listOf(p.optString("folder"), p.optString("name")).filter { it.isNotEmpty() }.joinToString(" · ")
                if (place.isNotEmpty()) Text(place, style = MaterialTheme.typography.labelMedium)
                Text(p.optString("message"), style = MaterialTheme.typography.bodySmall)
                if (p.optString("action") == "dismiss") {
                    OutlinedButton(onClick = {
                        scope.launch {
                            runCatching {
                                core.api("POST", "/problems/dismiss", JSONObject().put("kind", p.optString("kind"))
                                    .put("folder", p.optString("folder")).put("device", p.optString("device")))
                            }.onFailure { error = it.message }
                        }
                    }) { Text(stringResource(R.string.dismiss)) }
                }
            }
        }
        val offered = st.optJSONArray("offered")?.objects().orEmpty()
        items(offered) { o ->
            val name = o.optString("label").ifEmpty { o.optString("id") }
            Section(stringResource(R.string.offered_folder, name)) {
                val path = File(Environment.getExternalStorageDirectory(), name.replace('/', '_')).path
                Text(stringResource(R.string.offered_path, path), style = MaterialTheme.typography.bodySmall)
                Button(onClick = {
                    scope.launch {
                        runCatching {
                            core.api("POST", "/folders", JSONObject().put("id", o.optString("id")).put("path", path))
                        }.onFailure { error = it.message }
                    }
                }) { Text(stringResource(R.string.accept)) }
            }
        }
        if (st.optInt("devices") == 0) {
            item {
                Section(stringResource(R.string.no_device)) {
                    Button(onClick = onPair) { Text(stringResource(R.string.add_device)) }
                }
            }
        }
        item { ErrorText(error) }
        item {
            SelectionContainer {
                Text(st.optString("deviceId"), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
            }
            Text(stringResource(R.string.version, st.optString("version")), style = MaterialTheme.typography.bodySmall)
        }
    }
}
