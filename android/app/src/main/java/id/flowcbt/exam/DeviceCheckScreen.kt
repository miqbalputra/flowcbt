package id.flowcbt.exam

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

private val FlowBg = Color(0xFFF3F6FA)
private val FlowCard = Color(0xFFFFFFFF)
private val FlowPrimary = Color(0xFF1957BB)
private val FlowText = Color(0xFF172033)
private val FlowMuted = Color(0xFF7A8493)
private val FlowGreen = Color(0xFF2EAD5B)
private val FlowWarn = Color(0xFFE59A1A)
private val FlowBorder = Color(0xFFD7DFEA)

private data class CheckRow(
    val key: String,
    val title: String,
    val subtitle: String,
    val ok: Boolean,
    val mandatory: Boolean,
)

private fun rowsFor(status: DeviceStatus): List<CheckRow> = listOf(
    CheckRow(
        key = "usage",
        title = "Permission Monitoring (Usage Access)",
        subtitle = if (status.usageAccess) "Aktif" else "Belum diizinkan",
        ok = status.usageAccess,
        mandatory = true,
    ),
    CheckRow(
        key = "dnd",
        title = "Mode Jangan Ganggu (DND)",
        subtitle = if (status.dndAccess) "Aktif" else "Belum diizinkan",
        ok = status.dndAccess,
        mandatory = true,
    ),
    CheckRow(
        key = "bluetooth",
        title = "Bluetooth",
        subtitle = if (status.bluetoothEnabled) "Aktif" else "Nonaktif",
        ok = true,
        mandatory = false,
    ),
    CheckRow(
        key = "location",
        title = "Lokasi",
        subtitle = if (status.locationPermission) "Diizinkan" else "Belum diizinkan",
        ok = status.locationPermission,
        mandatory = true,
    ),
    CheckRow(
        key = "gps",
        title = "Lokasi/GPS",
        subtitle = if (status.gpsEnabled) "Aktif" else "Tidak aktif",
        ok = status.gpsEnabled,
        mandatory = true,
    ),
    CheckRow(
        key = "autorotate",
        title = "Auto Rotate",
        subtitle = if (status.autoRotateEnabled) "Aktif" else "Tidak aktif",
        ok = status.autoRotateEnabled,
        mandatory = false,
    ),
    CheckRow(
        key = "silent",
        title = "Mode Senyap/Getar",
        subtitle = if (status.silentOrVibrate) "Aktif" else "Tidak aktif",
        ok = status.silentOrVibrate,
        mandatory = false,
    ),
    CheckRow(
        key = "root",
        title = "Status Root Device",
        subtitle = if (status.rootDetected) "Perangkat terdeteksi root" else "Perangkat tidak terdeteksi root",
        ok = !status.rootDetected,
        mandatory = true,
    ),
)

@Composable
fun FlowCBTTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = androidx.compose.material3.lightColorScheme(
            primary = FlowPrimary,
            onPrimary = Color.White,
            background = FlowBg,
            surface = FlowCard,
            onSurface = FlowText,
        ),
        content = content,
    )
}

@Composable
fun DeviceCheckScreen(
    status: DeviceStatus,
    onRecheck: () -> Unit,
    onOpenSettings: (String) -> Unit,
    onContinue: () -> Unit,
) {
    val rows = rowsFor(status)
    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(FlowBg)
            .verticalScroll(rememberScrollState())
            .padding(horizontal = 18.dp, vertical = 20.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Text(
            text = "Nilayku",
            color = FlowPrimary,
            fontSize = 20.sp,
            fontWeight = FontWeight.Bold,
            textAlign = TextAlign.Center,
            modifier = Modifier.fillMaxWidth(),
        )
        Text(
            text = "Ujian tenang, nilai jelas.",
            color = FlowMuted,
            fontSize = 12.sp,
            textAlign = TextAlign.Center,
            modifier = Modifier.fillMaxWidth(),
        )
        Spacer(Modifier.height(10.dp))
        Text(
            text = "Persiapan Ujian",
            color = FlowText,
            fontSize = 25.sp,
            fontWeight = FontWeight.Bold,
            textAlign = TextAlign.Center,
            modifier = Modifier.fillMaxWidth(),
        )
        Spacer(Modifier.height(16.dp))

        Surface(
            modifier = Modifier.fillMaxWidth(),
            shape = RoundedCornerShape(22.dp),
            color = FlowCard,
            shadowElevation = 3.dp,
        ) {
            Column(modifier = Modifier.padding(horizontal = 18.dp, vertical = 20.dp)) {
                Text(
                    text = "Status Perangkat",
                    color = FlowText,
                    fontSize = 23.sp,
                    fontWeight = FontWeight.Bold,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.fillMaxWidth(),
                )
                Spacer(Modifier.height(12.dp))

                rows.forEach { row ->
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { onOpenSettings(row.key) }
                            .padding(vertical = 9.dp),
                        verticalAlignment = Alignment.Top,
                    ) {
                        Box(
                            modifier = Modifier
                                .padding(top = 2.dp)
                                .size(24.dp)
                                .background(if (row.ok) FlowGreen else FlowWarn, CircleShape),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = if (row.ok) "✓" else "!",
                                color = Color.White,
                                fontSize = 15.sp,
                                fontWeight = FontWeight.Bold,
                            )
                        }
                        Spacer(Modifier.width(12.dp))
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = row.title,
                                color = FlowText,
                                fontSize = 15.5.sp,
                                fontWeight = FontWeight.Bold,
                                lineHeight = 20.sp,
                            )
                            Spacer(Modifier.height(2.dp))
                            Text(
                                text = row.subtitle,
                                color = FlowMuted,
                                fontSize = 14.sp,
                            )
                        }
                    }
                }

                Spacer(Modifier.height(14.dp))
                OutlinedButton(
                    onClick = onRecheck,
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(54.dp),
                    shape = RoundedCornerShape(27.dp),
                    border = androidx.compose.foundation.BorderStroke(2.dp, FlowPrimary),
                ) {
                    Text(
                        text = "Periksa Pengaturan",
                        color = FlowPrimary,
                        fontSize = 16.sp,
                        fontWeight = FontWeight.Bold,
                    )
                }
                Spacer(Modifier.height(8.dp))
                Text(
                    text = "Ketuk baris status untuk membuka pengaturan izin terkait.",
                    color = FlowMuted,
                    fontSize = 11.5.sp,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        }

        Spacer(Modifier.height(18.dp))
        if (!status.ready) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.Top,
            ) {
                Box(
                    modifier = Modifier
                        .padding(top = 2.dp)
                        .size(24.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Box(
                        modifier = Modifier
                            .size(22.dp)
                            .border(2.dp, FlowWarn, CircleShape),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text("!", color = FlowWarn, fontSize = 14.sp, fontWeight = FontWeight.Bold)
                    }
                }
                Spacer(Modifier.width(10.dp))
                Column {
                    Text(
                        text = "Perangkat belum siap untuk ujian",
                        color = FlowText,
                        fontSize = 16.sp,
                        fontWeight = FontWeight.Bold,
                    )
                    Spacer(Modifier.height(4.dp))
                    Text(
                        text = "Masih ada pengaturan perangkat yang belum sesuai. Tekan Periksa Pengaturan untuk meninjau status izin yang diperlukan.",
                        color = FlowMuted,
                        fontSize = 14.sp,
                        lineHeight = 20.sp,
                    )
                }
            }
        } else {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Box(
                    modifier = Modifier
                        .size(24.dp)
                        .background(FlowGreen, CircleShape),
                    contentAlignment = Alignment.Center,
                ) {
                    Text("✓", color = Color.White, fontSize = 15.sp, fontWeight = FontWeight.Bold)
                }
                Spacer(Modifier.width(10.dp))
                Text(
                    text = "Perangkat siap untuk ujian",
                    color = FlowGreen,
                    fontSize = 16.sp,
                    fontWeight = FontWeight.Bold,
                )
            }
        }

        Spacer(Modifier.height(20.dp))
        Button(
            onClick = onContinue,
            enabled = status.ready,
            modifier = Modifier
                .fillMaxWidth()
                .height(56.dp),
            shape = RoundedCornerShape(28.dp),
            colors = ButtonDefaults.buttonColors(
                containerColor = FlowPrimary,
                contentColor = Color.White,
                disabledContainerColor = FlowWarn.copy(alpha = 0.55f),
                disabledContentColor = Color.White,
            ),
        ) {
            Text(
                text = "Lanjut ke Ujian",
                fontSize = 16.sp,
                fontWeight = FontWeight.Bold,
                modifier = Modifier.alpha(1f),
            )
        }
        if (!status.ready) {
            Spacer(Modifier.height(8.dp))
            Text(
                text = "Lengkapi status wajib (Usage Access, DND, Lokasi, GPS, dan tidak root) untuk melanjutkan.",
                color = FlowMuted,
                fontSize = 11.5.sp,
                textAlign = TextAlign.Center,
            )
        }
        Spacer(Modifier.height(16.dp))
    }
}
