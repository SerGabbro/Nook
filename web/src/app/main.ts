import { mount } from 'svelte';
import '../lib/base.css';
import { APP_NAME } from '../lib/brand';
import { startRouter } from '../lib/router.svelte';
import App from './App.svelte';

document.title = APP_NAME;
startRouter();
mount(App, { target: document.getElementById('app')! });
