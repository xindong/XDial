package com.xd.xdial.android;

import android.content.Intent;
import android.content.res.Configuration;
import android.database.Cursor;
import android.graphics.drawable.GradientDrawable;
import android.os.Build;
import android.net.Uri;
import android.os.Bundle;
import android.provider.OpenableColumns;
import android.text.*;
import android.view.*;
import android.widget.*;
import java.io.*;
import java.nio.ByteBuffer;
import java.nio.charset.StandardCharsets;
import java.util.Locale;
import libbox.Libbox;
import org.json.*;

public final class AddSubscriptionActivity extends LocalizedActivity {
 private static final int PICK_FILE=1, MAX_BYTES=1024*1024;
 private static final String[] FORMATS={"auto","clash","surge","base64"};
 private EditText name,url;
 private Spinner format,strategy;
 private Button confirm,choose,useUrl,cancel;
 private TextView file,status;
 private LinearLayout results;
 private FrameLayout overlay;
 private LinearLayout sheet;
 private ScrollView scroll;
 private View grip;
 private boolean expanded;
 private boolean tracking,settling;
 private int availableHeight(){return overlay.getHeight()-overlay.getPaddingTop()-overlay.getPaddingBottom();}
 private SettingsForm previewForm;
 private String content="",filename="",error="",progress="";
 private JSONObject parsed;
 private boolean saving;
 private String t(String zh,String en){return AppLanguage.english(this)?en:zh;}
 private int dp(int size){return Math.round(getResources().getDisplayMetrics().density*size);}
 private LinearLayout column(){LinearLayout view=new LinearLayout(this);view.setOrientation(LinearLayout.VERTICAL);return view;}
 private void type(TextView view,int size,int color,boolean medium){view.setTextSize(size);view.setTextColor(getColor(color));view.setTypeface(android.graphics.Typeface.create(medium?"sans-serif-medium":"sans-serif",0));view.setLetterSpacing(0);}
 private Button button(String label,Runnable action){Button view=new Button(this,null,android.R.attr.borderlessButtonStyle);view.setText(label);view.setAllCaps(false);type(view,16,R.color.home_card_accent,false);view.setMinWidth(dp(68));view.setMinimumWidth(dp(68));view.setTextColor(new android.content.res.ColorStateList(new int[][]{{-android.R.attr.state_enabled},{}},new int[]{getColor(R.color.home_card_tertiary),getColor(R.color.home_card_accent)}));view.setOnClickListener(clicked->action.run());return view;}
 private EditText field(LinearLayout group,String hint){EditText view=new EditText(this);view.setSingleLine();view.setHint(hint);type(view,16,R.color.home_card_ink,false);view.setHintTextColor(getColor(R.color.home_card_secondary));view.setBackground(null);view.setPadding(dp(16),0,dp(16),0);view.setMinHeight(dp(48));view.setSaveEnabled(false);view.setImportantForAutofill(View.IMPORTANT_FOR_AUTOFILL_NO);view.setOnFocusChangeListener((field,focused)->{if(focused)setExpanded(true);});group.addView(view);return view;}
 private Spinner picker(LinearLayout group,String title,String... options){
  LinearLayout row=new LinearLayout(this);row.setGravity(Gravity.CENTER_VERTICAL);row.setPaddingRelative(dp(16),0,dp(16),0);group.addView(row);
  TextView label=new TextView(this);label.setText(title);type(label,16,R.color.home_card_ink,false);row.addView(label,new LinearLayout.LayoutParams(0,-2,1));
  Spinner view=new Spinner(this,Spinner.MODE_DROPDOWN);view.setContentDescription(title);view.setBackgroundColor(android.graphics.Color.TRANSPARENT);view.setMinimumHeight(dp(48));
  ArrayAdapter<String> adapter=new ArrayAdapter<String>(this,android.R.layout.simple_spinner_dropdown_item,options){@Override public View getView(int position,View recycled,ViewGroup parent){TextView value=new TextView(AddSubscriptionActivity.this);value.setText(getItem(position));type(value,15,R.color.home_card_secondary,false);value.setGravity(Gravity.END|Gravity.CENTER_VERTICAL);return value;}};
  view.setAdapter(adapter);row.addView(view);ImageView arrow=new ImageView(this);arrow.setImageResource(R.drawable.home_chevron);arrow.setColorFilter(getColor(R.color.home_card_tertiary));arrow.setRotation(90);LinearLayout.LayoutParams icon=new LinearLayout.LayoutParams(dp(11),dp(14));icon.setMarginStart(dp(8));row.addView(arrow,icon);row.setOnClickListener(clicked->{if(view.isEnabled())view.performClick();});return view;
 }
 @Override protected void onCreate(Bundle state){
  super.onCreate(state);getWindow().addFlags(WindowManager.LayoutParams.FLAG_SECURE);
  boolean dark=(getResources().getConfiguration().uiMode&Configuration.UI_MODE_NIGHT_MASK)==Configuration.UI_MODE_NIGHT_YES;
  LinearLayout page=createSheet(dark);
  if(state==null&&android.animation.ValueAnimator.areAnimatorsEnabled())sheet.getViewTreeObserver().addOnPreDrawListener(new ViewTreeObserver.OnPreDrawListener(){
   public boolean onPreDraw(){
    sheet.getViewTreeObserver().removeOnPreDrawListener(this);
    sheet.setTranslationY(sheet.getHeight()+overlay.getPaddingBottom());
    grip.setEnabled(false);
    sheet.animate().translationY(0).setDuration(320).setInterpolator(new android.view.animation.DecelerateInterpolator()).withEndAction(()->grip.setEnabled(true)).start();
    return true;
   }
  });
  LinearLayout bar=new LinearLayout(this);bar.setGravity(Gravity.CENTER_VERTICAL);page.addView(bar);cancel=button(t("取消","Cancel"),this::finish);bar.addView(cancel);
  TextView title=new TextView(this);title.setText(t("添加订阅","Add Subscription"));title.setGravity(Gravity.CENTER);type(title,17,R.color.home_card_ink,true);bar.addView(title,new LinearLayout.LayoutParams(0,-2,1));confirm=button("",this::submit);bar.addView(confirm);
  scroll=new ScrollView(this);page.addView(scroll,new LinearLayout.LayoutParams(-1,0,1));LinearLayout body=column();body.setPadding(dp(16),0,dp(16),dp(20));scroll.addView(body);SettingsForm form=new SettingsForm(body,dark);
  TextView caption=new TextView(this);caption.setText(t("订阅信息","Subscription"));type(caption,13,R.color.home_card_secondary,false);caption.setPaddingRelative(dp(16),dp(8),dp(16),dp(6));if(Build.VERSION.SDK_INT>=28)caption.setAccessibilityHeading(true);body.addView(caption);
  LinearLayout group=column();group.setBackground(HomeCard.shape(getColor(R.color.home_card_surface),dp(14)));group.setClipToOutline(true);GradientDrawable divider=new GradientDrawable();divider.setColor(getColor(R.color.home_card_hairline));divider.setSize(1,1);group.setDividerDrawable(divider);group.setShowDividers(LinearLayout.SHOW_DIVIDER_MIDDLE);group.setDividerPadding(dp(16));body.addView(group);
  name=field(group,t("名称（可选）","Name (optional)"));url=field(group,t("订阅 URL","Subscription URL"));url.setInputType(InputType.TYPE_CLASS_TEXT|InputType.TYPE_TEXT_VARIATION_URI|InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
  file=new TextView(this);file.setPadding(dp(16),dp(10),dp(16),dp(10));file.setCompoundDrawablesRelativeWithIntrinsicBounds(R.drawable.settings_doc,0,0,0);file.setCompoundDrawablePadding(dp(12));group.addView(file);useUrl=form.action(group,t("改用 URL","Use URL Instead"),()->{content="";filename="";reset();});choose=form.icon(group,t("选择本地文件","Choose Local File"),R.drawable.subscription_folder,false,this::pick);type(choose,16,R.color.home_card_accent,false);choose.setCompoundDrawablePadding(dp(10));
  format=picker(group,t("格式","Format"),t("自动识别","Auto detect"),"Clash","Surge","Base64");strategy=picker(group,t("策略","Strategy"),t("自动选优","Auto Best"),t("手动选择","Manual Select"));
  status=new TextView(this);status.setAccessibilityLiveRegion(View.ACCESSIBILITY_LIVE_REGION_POLITE);body.addView(status);results=column();body.addView(results);previewForm=new SettingsForm(results,dark);
  url.addTextChangedListener(new TextWatcher(){public void beforeTextChanged(CharSequence text,int start,int count,int after){} public void onTextChanged(CharSequence text,int start,int before,int count){reset();} public void afterTextChanged(Editable text){}});
  format.setOnItemSelectedListener(new AdapterView.OnItemSelectedListener(){public void onNothingSelected(AdapterView<?> parent){} public void onItemSelected(AdapterView<?> parent,View view,int position,long id){reset();}});update();
 }
 private String source(){return url.getText().toString().trim();}
 static int sheetHeight(int available,boolean large,int topGap){return large?available-Math.min(topGap,available/2):available-available/2;}
 private void setExpanded(boolean large){expanded=large;overlay.requestLayout();grip.setContentDescription(large?t("收起面板","Collapse sheet"):t("展开面板","Expand sheet"));}
 private LinearLayout createSheet(boolean dark){
  overlay=new FrameLayout(this){@Override protected void onMeasure(int width,int height){
   int available=Math.max(0,MeasureSpec.getSize(height)-getPaddingTop()-getPaddingBottom());
   sheet.getLayoutParams().height=sheetHeight(available,expanded||tracking,dp(12));super.onMeasure(width,height);
  }};
  if(Build.VERSION.SDK_INT>=30){getWindow().setDecorFitsSystemWindows(false);overlay.setOnApplyWindowInsetsListener((view,insets)->{
   android.graphics.Insets safe=insets.getInsets(WindowInsets.Type.systemBars()|WindowInsets.Type.displayCutout()|WindowInsets.Type.ime());view.setPadding(safe.left,safe.top,safe.right,safe.bottom);if(insets.isVisible(WindowInsets.Type.ime())&&!expanded)setExpanded(true);return insets;
  });}else overlay.setFitsSystemWindows(true);
  overlay.setOnClickListener(view->{if(!saving)finish();});overlay.setImportantForAccessibility(View.IMPORTANT_FOR_ACCESSIBILITY_NO);
  sheet=column();sheet.setClickable(true);sheet.setFocusableInTouchMode(true);sheet.requestFocus();float radius=dp(20);GradientDrawable surface=new GradientDrawable();surface.setColor(dark?0xff1c2629:0xfff2f2f7);surface.setCornerRadii(new float[]{radius,radius,radius,radius,0,0,0,0});sheet.setBackground(surface);overlay.addView(sheet,new FrameLayout.LayoutParams(-1,0,Gravity.BOTTOM));
  FrameLayout handle=new FrameLayout(this);grip=handle;sheet.addView(handle,-1,dp(28));View mark=new View(this);GradientDrawable pill=new GradientDrawable();pill.setCornerRadius(dp(3));pill.setColor(dark?0xff757579:0xffb7b7bc);mark.setBackground(pill);handle.addView(mark,new FrameLayout.LayoutParams(dp(38),dp(5),Gravity.CENTER));
  handle.setFocusable(true);handle.setOnClickListener(view->resizeFromHandle(!expanded));handle.setOnTouchListener(new View.OnTouchListener(){float startY;int startHeight;boolean moved;public boolean onTouch(View view,MotionEvent event){float distance=event.getRawY()-startY;switch(event.getActionMasked()){
   case MotionEvent.ACTION_DOWN:if(settling)return true;startY=event.getRawY();startHeight=sheet.getHeight();moved=false;return true;
   case MotionEvent.ACTION_MOVE:if(settling)return true;if(!moved&&Math.abs(distance)>ViewConfiguration.get(AddSubscriptionActivity.this).getScaledTouchSlop()){moved=true;tracking=true;overlay.requestLayout();}if(moved){int full=sheetHeight(availableHeight(),true,dp(12));sheet.setTranslationY(Math.max(0,Math.min(full,full-startHeight+distance)));}return true;
   case MotionEvent.ACTION_CANCEL:if(tracking&&!settling)settle(expanded,false);return true;
   case MotionEvent.ACTION_UP:if(settling)return true;if(!moved){view.performClick();return true;}settle(Math.abs(distance)>dp(32)?distance<0:expanded,!expanded&&!saving&&distance>dp(48));return true;
   default:return true;
  }}});setExpanded(false);setContentView(overlay);return sheet;
 }
 private void settle(boolean large,boolean dismiss){
  settling=true;int available=availableHeight(),full=sheetHeight(available,true,dp(12));float target=dismiss?full+overlay.getPaddingBottom():full-sheetHeight(available,large,dp(12));
  sheet.animate().translationY(target).setDuration(200).setInterpolator(new android.view.animation.DecelerateInterpolator()).withEndAction(()->{
   if(isDestroyed()||isFinishing())return;if(dismiss){finish();overridePendingTransition(0,0);return;}
   tracking=false;settling=false;sheet.setTranslationY(0);resizeFromHandle(large);
  }).start();
 }
 private void resizeFromHandle(boolean large){if(!large){sheet.requestFocus();getSystemService(android.view.inputmethod.InputMethodManager.class).hideSoftInputFromWindow(sheet.getWindowToken(),0);}setExpanded(large);}
 private void reset(){parsed=null;error="";results.removeAllViews();update();}
 private void update(){
  boolean local=!content.isEmpty(),idle=progress.isEmpty();url.setVisibility(local?View.GONE:View.VISIBLE);file.setVisibility(local?View.VISIBLE:View.GONE);file.setText(filename);useUrl.setVisibility(local?View.VISIBLE:View.GONE);
  choose.setEnabled(idle);useUrl.setEnabled(idle);url.setEnabled(idle);format.setEnabled(idle);cancel.setEnabled(!saving);name.setEnabled(!saving);strategy.setEnabled(!saving);
  confirm.setText(parsed==null?t("解析","Parse"):t("添加","Add"));confirm.setEnabled(idle&&(local||!source().isEmpty()));status.setText(idle?error:progress);status.setVisibility(status.length()==0?View.GONE:View.VISIBLE);
 }
 private void pick(){try{startActivityForResult(new Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*"),PICK_FILE);}catch(android.content.ActivityNotFoundException unavailable){error=t("无法打开文件选择器","File picker unavailable");update();}}
 private String displayName(Uri uri){try(Cursor cursor=getContentResolver().query(uri,new String[]{OpenableColumns.DISPLAY_NAME},null,null,null)){if(cursor!=null&&cursor.moveToFirst()&&!cursor.isNull(0))return cursor.getString(0);}return "";}
 private String stem(){int dot=filename.lastIndexOf('.');return dot>0?filename.substring(0,dot):filename;}
 @Override protected void onActivityResult(int request,int result,Intent data){
  super.onActivityResult(request,result,data);if(request!=PICK_FILE||result!=RESULT_OK||data==null||data.getData()==null)return;
  Uri uri=data.getData();progress=t("正在读取文件…","Reading file…");reset();new Thread(()->{
   try{if(!"content".equals(uri.getScheme()))throw new IOException();String label=displayName(uri);String value;
    try(InputStream stream=getContentResolver().openInputStream(uri)){value=readText(stream);}
    done(()->{content=value;filename=label;url.setText("");if(name.getText().toString().trim().isEmpty())name.setText(stem());reset();});
   }catch(Exception failure){fail(t("请选择不超过 1 MiB 的非空 UTF-8 文本文件。","Choose a nonempty UTF-8 text file no larger than 1 MiB."));}
  },"subscription-file").start();
 }
 static String readText(InputStream stream)throws IOException{
  if(stream==null)throw new IOException();ByteArrayOutputStream bytes=new ByteArrayOutputStream();byte[] buffer=new byte[8192];int count;
  while((count=stream.read(buffer))!=-1){if(bytes.size()+count>MAX_BYTES)throw new IOException();bytes.write(buffer,0,count);}
  if(bytes.size()==0)throw new IOException();return StandardCharsets.UTF_8.newDecoder().decode(ByteBuffer.wrap(bytes.toByteArray())).toString();
 }
 private void done(Runnable action){runOnUiThread(()->{if(isFinishing()||isDestroyed())return;progress="";saving=false;action.run();update();});}
 private void fail(String message){done(()->error=message);}
 @Override public void onBackPressed(){if(!saving)super.onBackPressed();}
 private void submit(){
  if(!progress.isEmpty())return;String address=source(),kind=FORMATS[format.getSelectedItemPosition()],input=content;error="";
  if(parsed==null){progress=t("正在解析订阅…","Parsing subscription…");update();new Thread(()->{
   try{if(input.isEmpty())Libbox.validateProfileSourceURL(address);JSONObject result=new JSONObject(Libbox.parseSubscription(address,input,kind));JSONArray lines=result.getJSONArray("lines");if(lines.length()==0)throw new JSONException("No nodes");done(()->preview(result,lines));}catch(Exception failure){fail(t("订阅解析失败，请检查来源和格式。","Parsing failed. Check the source and format."));}
  },"subscription-parse").start();return;}
  String label=name.getText().toString().trim();if(label.isEmpty())label=input.isEmpty()?Uri.parse(address).getHost():stem();String title=label==null||label.isEmpty()?t("订阅","Subscription"):label;
  JSONObject result=parsed;String policy=strategy.getSelectedItemPosition()==0?"urltest":"selector";saving=true;progress=t("正在保存…","Saving…");update();new Thread(()->{
   try{SubscriptionRefresh.savePreview(this,title,address,kind,policy,result);done(this::finish);}catch(Exception failure){fail(t("未保存订阅，请确认连接已断开后重试。","Subscription not saved. Disconnect and try again."));}
  },"subscription-add").start();
 }
 private int count(JSONObject result,String key){JSONArray values=result.optJSONArray(key);return values==null?0:values.length();}
 private void preview(JSONObject result,JSONArray lines){
  parsed=result;results.removeAllViews();LinearLayout group=previewForm.group(t("解析结果","Parsed Result"));int total=lines.length();previewForm.value(group,String.format(Locale.getDefault(),t("%d 个节点 · %d 个策略组 · %d 条规则","%d nodes · %d groups · %d rules"),total,count(result,"proxy_groups"),count(result,"rules")));
  for(int pos=0;pos<Math.min(8,total);pos++){JSONObject node=lines.optJSONObject(pos);if(node!=null)previewForm.status(group,node.optString("name")).setText(typeLabel(node.optString("type")));}
  if(total>8)previewForm.value(group,String.format(Locale.getDefault(),t("另有 %d 个节点","%d more nodes"),total-8));
  setExpanded(true);sheet.requestFocus();getSystemService(android.view.inputmethod.InputMethodManager.class).hideSoftInputFromWindow(sheet.getWindowToken(),0);scroll.post(()->scroll.smoothScrollTo(0,results.getTop()));
 }
 private static String typeLabel(String type){switch(type){case "direct":return "Direct";case "vpn":return "AnyConnect";case "trojan":return "Trojan";case "shadowsocks":case "ss":return "Shadowsocks";case "vmess":return "VMess";case "tailscale":return "Tailscale";default:return type;}}
}
