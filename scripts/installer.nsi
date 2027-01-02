Unicode true
RequestExecutionLevel user
ManifestDPIAware true
SetCompressor /SOLID lzma
AllowSkipFiles off

!include "MUI2.nsh"
!include "x64.nsh"

!define UNINSTALL_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\QuailHarness"
!define WEBVIEW_KEY "Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"
!define UNINSTALL_EXE "Uninstall-QuailHarness.exe"

Name "QuailHarness ${VERSION}"
OutFile "${OUTPUT}"
InstallDir "$LOCALAPPDATA\Programs\QuailHarness"
VIProductVersion "${FILE_VERSION}"
VIAddVersionKey "ProductName" "QuailHarness"
VIAddVersionKey "CompanyName" "SuperQuail"
VIAddVersionKey "FileDescription" "QuailHarness Windows x64 安装程序"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "© SuperQuail"

!define MUI_ICON "${ICON}"
!define MUI_UNICON "${ICON}"
!define MUI_FINISHPAGE_RUN "$INSTDIR\QuailHarness.exe"
!define MUI_FINISHPAGE_RUN_NOTCHECKED
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"

Function .onInit
  ${IfNot} ${IsNativeAMD64}
    MessageBox MB_ICONSTOP|MB_OK "此安装包适用于 Windows x64。" /SD IDOK
    Abort
  ${EndIf}

  SetRegView 32
  ReadRegStr $0 HKLM "${WEBVIEW_KEY}" "pv"
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    ReadRegStr $0 HKCU "${WEBVIEW_KEY}" "pv"
    ${If} $0 == ""
    ${OrIf} $0 == "0.0.0.0"
      MessageBox MB_ICONEXCLAMATION|MB_YESNO "请先安装 Microsoft Edge WebView2 运行时，再重新运行安装程序。现在打开官方下载页吗？" /SD IDNO IDNO +2
      ExecShell "open" "https://developer.microsoft.com/microsoft-edge/webview2/"
      Abort
    ${EndIf}
  ${EndIf}

  SetRegView 64
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"
  ${If} $0 != ""
    StrCpy $INSTDIR $0
  ${EndIf}
FunctionEnd

Section "QuailHarness"
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"
  ${If} $0 != $INSTDIR
    ${If} $0 != ""
      MessageBox MB_ICONSTOP|MB_OK "请在原目录 $0 更新，或先卸载已安装的版本。" /SD IDOK
      Abort
    ${EndIf}
    ${If} ${FileExists} "$INSTDIR\QuailHarness.exe"
    ${OrIf} ${FileExists} "$INSTDIR\${UNINSTALL_EXE}"
      MessageBox MB_ICONSTOP|MB_OK "目标目录已有同名文件，请选择其他目录。" /SD IDOK
      Abort
    ${EndIf}
  ${EndIf}

  ClearErrors
  SetOutPath "$INSTDIR"
  File /oname=QuailHarness.exe "${APP}"
  WriteUninstaller "$INSTDIR\${UNINSTALL_EXE}"
  CreateShortcut "$SMPROGRAMS\QuailHarness.lnk" "$INSTDIR\QuailHarness.exe"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayName" "QuailHarness"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "Publisher" "SuperQuail"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "DisplayIcon" "$INSTDIR\QuailHarness.exe"
  WriteRegStr HKCU "${UNINSTALL_KEY}" "UninstallString" '"$INSTDIR\${UNINSTALL_EXE}"'
  WriteRegStr HKCU "${UNINSTALL_KEY}" "QuietUninstallString" '"$INSTDIR\${UNINSTALL_EXE}" /S'
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1
  ${If} ${Errors}
    MessageBox MB_ICONSTOP|MB_OK "未能完成安装，请检查目标目录和当前用户的写入权限。" /SD IDOK
    Abort
  ${EndIf}
SectionEnd

Section "Uninstall"
  SetRegView 64
  ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"
  ${If} $0 != $INSTDIR
    MessageBox MB_ICONSTOP|MB_OK "安装目录不匹配，请从 Windows 设置中卸载 QuailHarness。" /SD IDOK
    Abort
  ${EndIf}
  ClearErrors
  Delete "$INSTDIR\QuailHarness.exe"
  ${If} ${Errors}
    MessageBox MB_ICONSTOP|MB_OK "无法删除程序，请退出 QuailHarness 后重试。" /SD IDOK
    Abort
  ${EndIf}
  Delete "$SMPROGRAMS\QuailHarness.lnk"
  Delete "$INSTDIR\${UNINSTALL_EXE}"
  DeleteRegKey HKCU "${UNINSTALL_KEY}"
  RMDir "$INSTDIR"
SectionEnd
